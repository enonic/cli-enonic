package project

import (
	"archive/zip"
	"cli-enonic/internal/app/commands/app"
	"cli-enonic/internal/app/commands/common"
	"cli-enonic/internal/app/commands/remote"
	"cli-enonic/internal/app/commands/sandbox"
	"cli-enonic/internal/app/util"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/urfave/cli"
)

const XP_READY_TIMEOUT = 3 * time.Minute

// codelessJarPath returns build/libs/<short name>-<version>.jar, where the short name is the last segment
// of the application name (e.g. "myapp-1.0.0.jar" for "com.example.myapp" 1.0.0), the way gradle names
// the jar of an application.
func codelessJarPath(prjPath, appName, version string) string {
	return filepath.Join(prjPath, "build", "libs", destFromName(appName)+"-"+version+".jar")
}

func cmsDescriptorRequiredError(prjPath string) error {
	absPath, err := filepath.Abs(prjPath)
	if err != nil {
		absPath = prjPath
	}
	return fmt.Errorf("%s/%s is required for a codeless application but was not found in '%s'. "+
		"CLI builds only codeless applications that provide a schema, which XP reads from a %s/%s (or %s/%s) descriptor",
		common.CMS_DIR_NAME, common.CMS_DESCRIPTOR_FILES[0], absPath,
		common.CMS_DIR_NAME, common.CMS_DESCRIPTOR_FILES[0], common.CMS_DIR_NAME, common.CMS_DESCRIPTOR_FILES[1])
}

// loadCodelessApp reads the application descriptor and checks that the project can be packaged: the application
// name and version must be declared and valid (the jar has no manifest, XP reads them from the descriptor),
// the system versions must be valid when declared, and the CMS descriptor must be present.
func loadCodelessApp(prjPath string) (*common.AppDescriptor, error) {
	descriptor, err := common.ReadAppDescriptor(prjPath)
	if err != nil {
		return nil, err
	}
	if descriptor == nil {
		absPath, absErr := filepath.Abs(prjPath)
		if absErr != nil {
			absPath = prjPath
		}
		return nil, fmt.Errorf("application descriptor %s not found in '%s'", common.APP_DESCRIPTOR_FILES[0], absPath)
	}
	if err := common.ValidateAppName(descriptor.Name); err != nil {
		return nil, fmt.Errorf("%w (see %s)", err, common.APP_DESCRIPTOR_FILES[0])
	}
	if err := common.ValidateAppDescriptorVersions(descriptor); err != nil {
		return nil, fmt.Errorf("%w (see %s)", err, common.APP_DESCRIPTOR_FILES[0])
	}
	if common.FindCmsDescriptorFile(prjPath) == "" {
		return nil, cmsDescriptorRequiredError(prjPath)
	}
	return descriptor, nil
}

func addZipDir(zw *zip.Writer, name string, info fs.FileInfo) error {
	// directory entries mirror the project layout for whoever lists the jar; XP ignores them
	header := &zip.FileHeader{Name: name, Method: zip.Store, Modified: info.ModTime()}
	header.SetMode(info.Mode())
	_, err := zw.CreateHeader(header)
	return err
}

func addZipFile(zw *zip.Writer, name, path string, info fs.FileInfo) error {
	header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: info.ModTime()}
	header.SetMode(0644)
	w, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	_, err = io.Copy(w, src)
	return err
}

// isPackableFile reports whether a file is packaged into the jar: it must be a regular file at a path XP
// serves as a schema resource (see common.IsSchemaResourcePath); XP rejects a jar shipping anything else.
func isPackableFile(name, path string, info fs.FileInfo) bool {
	if !info.Mode().IsRegular() {
		fmt.Fprintf(os.Stderr, "Skipping '%s': not a regular file\n", path)
		return false
	}
	if !common.IsSchemaResourcePath(name) {
		fmt.Fprintf(os.Stderr, "Skipping '%s': not a schema resource\n", path)
		return false
	}
	return true
}

func addSchemaFile(zw *zip.Writer, name, path string, info fs.FileInfo) (bool, error) {
	if !isPackableFile(name, path, info) {
		return false, nil
	}
	if err := addZipFile(zw, name, path, info); err != nil {
		return false, err
	}
	return true, nil
}

// cmsEntry is a folder or a packable file found while walking the cms folder, in walk order.
type cmsEntry struct {
	name  string // zip entry name, with a trailing slash for folders
	path  string
	info  fs.FileInfo
	isDir bool
}

// collectCmsEntries walks cmsDir and returns its folders and packable files in walk order, with names
// relative to prjPath. Files that are not packaged (see isPackableFile) are left out.
func collectCmsEntries(prjPath, cmsDir string) ([]cmsEntry, error) {
	var entries []cmsEntry
	err := filepath.WalkDir(cmsDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(prjPath, path)
		if err != nil {
			return err
		}
		// zip entries always use forward slashes
		name := filepath.ToSlash(rel)

		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			entries = append(entries, cmsEntry{name: name + "/", path: path, info: info, isDir: true})
			return nil
		}
		if isPackableFile(name, path, info) {
			entries = append(entries, cmsEntry{name: name, path: path, info: info})
		}
		return nil
	})
	return entries, err
}

// parentDirs returns the zip names of all folders containing the entry, e.g. "cms/" and "cms/parts/"
// for "cms/parts/hero.yaml".
func parentDirs(name string) []string {
	var dirs []string
	for i := strings.LastIndex(name, "/"); i >= 0; i = strings.LastIndex(name[:i], "/") {
		dirs = append(dirs, name[:i+1])
	}
	return dirs
}

// writeCodelessJar packs a codeless application into a jar: the application descriptor as the first entry,
// followed by the application icon (when present) and the cms folder, all at the jar root. The jar has no
// manifest: XP installs a jar without one as a codeless application, reading what a manifest would declare
// (name, version, system version range) from the descriptor. Only schema resources are packaged (see
// isPackableFile); folders of cms are kept only when they contain (directly or in a subfolder) at least one
// packaged file, so no empty folders end up in the jar. Nothing else from the project folder is included.
func writeCodelessJar(prjPath, jarPath string) error {
	descriptorFile := common.FindAppDescriptorFile(prjPath)
	if descriptorFile == "" {
		return fmt.Errorf("application descriptor %s not found in '%s'", common.APP_DESCRIPTOR_FILES[0], prjPath)
	}
	for _, name := range common.APP_DESCRIPTOR_FILES[1:] {
		if other := filepath.Join(prjPath, name); other != descriptorFile {
			if stat, err := os.Stat(other); err == nil && stat.Mode().IsRegular() {
				fmt.Fprintf(os.Stderr, "Both %s and %s exist, packaging %s\n", filepath.Base(descriptorFile), name, filepath.Base(descriptorFile))
			}
		}
	}

	cmsDir := filepath.Join(prjPath, common.CMS_DIR_NAME)
	if stat, err := os.Stat(cmsDir); err != nil || !stat.IsDir() {
		return cmsDescriptorRequiredError(prjPath)
	}

	if err := os.MkdirAll(filepath.Dir(jarPath), 0755); err != nil {
		return err
	}
	file, err := os.Create(jarPath)
	if err != nil {
		return err
	}
	defer file.Close()

	zw := zip.NewWriter(file)

	info, err := os.Stat(descriptorFile)
	if err != nil {
		return err
	}
	if _, err := addSchemaFile(zw, filepath.Base(descriptorFile), descriptorFile, info); err != nil {
		return err
	}

	iconFile := filepath.Join(prjPath, common.APP_ICON_FILE)
	if info, err := os.Stat(iconFile); err == nil {
		if _, err := addSchemaFile(zw, common.APP_ICON_FILE, iconFile, info); err != nil {
			return err
		}
	}

	entries, err := collectCmsEntries(prjPath, cmsDir)
	if err != nil {
		return err
	}

	// only folders that contain a packaged file are written, so the jar has no empty folders
	usedDirs := make(map[string]bool)
	hasCmsDescriptor := false
	for _, entry := range entries {
		if entry.isDir {
			continue
		}
		for _, dir := range parentDirs(entry.name) {
			usedDirs[dir] = true
		}
		if isCmsDescriptorEntry(entry.name) {
			hasCmsDescriptor = true
		}
	}
	if !hasCmsDescriptor {
		return cmsDescriptorRequiredError(prjPath)
	}

	for _, entry := range entries {
		if entry.isDir {
			if usedDirs[entry.name] {
				if err := addZipDir(zw, entry.name, entry.info); err != nil {
					return err
				}
			}
			continue
		}
		if err := addZipFile(zw, entry.name, entry.path, entry.info); err != nil {
			return err
		}
	}

	if err := zw.Close(); err != nil {
		return err
	}
	return file.Close()
}

func isCmsDescriptorEntry(name string) bool {
	for _, file := range common.CMS_DESCRIPTOR_FILES {
		if name == common.CMS_DIR_NAME+"/"+file {
			return true
		}
	}
	return false
}

func buildCodelessJar(prjPath string, descriptor *common.AppDescriptor) string {
	jarPath := codelessJarPath(prjPath, descriptor.Name, descriptor.Version)
	fmt.Fprintf(os.Stderr, "Building codeless application '%s' %s...\n", descriptor.Name, descriptor.Version)

	err := writeCodelessJar(prjPath, jarPath)
	util.Fatal(err, "Could not build application: ")

	fmt.Fprintf(os.Stderr, "Built %s\n", jarPath)
	return jarPath
}

// waitForXpReady polls XP until the application install endpoint is available: GET on it answers 405 once the
// endpoint is registered, 404 before that and connection errors before Jetty is up. The endpoint polled is the one
// the installation uses: the management API (XP 8.2 and later), which a virtual host may expose while the legacy
// REST resources are switched off, or the legacy app/install.
func waitForXpReady(c *cli.Context, sandboxName string, timeout time.Duration) {
	req := common.CreateRequest(c, "GET", installReadinessPath(common.ServerApis(c)), nil)

	common.StartSpinner(fmt.Sprintf("Waiting for sandbox '%s' to become ready", sandboxName))
	deadline := time.Now().Add(timeout)
	lastResponse := "no response"
	for {
		res, err := common.SendRequestRaw(c, req, 1)
		if err == nil {
			res.Body.Close()
			lastResponse = res.Status
			if res.StatusCode == http.StatusMethodNotAllowed {
				common.StopSpinner()
				fmt.Fprintln(os.Stderr, "Done")
				return
			}
		}
		if time.Now().After(deadline) {
			common.StopSpinner()
			fmt.Fprintf(os.Stderr, "\nTimed out waiting for sandbox '%s' to become ready (last response: %s)\n", sandboxName, lastResponse)
			os.Exit(1)
		}
		time.Sleep(time.Second)
	}
}

// installReadinessPath is the install endpoint polled for readiness, see waitForXpReady
func installReadinessPath(server bool) string {
	if server {
		return common.ServerApiPath("app", "install")
	}
	return "app/install"
}

// ensureCodelessProjectData resolves project data for a codeless application. Unlike gradle projects a sandbox
// is optional: it is used only when already linked to the project; otherwise the application is installed
// to the active remote (e.g. an XP instance not managed by CLI).
func ensureCodelessProjectData(c *cli.Context) *common.ProjectData {
	ensureValidProjectFolder(".")
	projectData := common.ReadProjectData(".")

	if sandbox.Exists(projectData.Sandbox) {
		// regular flow: validates the sandbox, XP version and distro
		projectData, _ = ensureProjectDataExists(c, ".", "", "A sandbox is required to install the project, "+
			"do you want to create one")
		return projectData
	}

	if projectData.Sandbox != "" {
		fmt.Fprintf(os.Stderr, "Sandbox '%s' linked to the project does not exist.\n", projectData.Sandbox)
	}
	return projectData
}

func mustLoadCodelessApp(prjPath string) *common.AppDescriptor {
	descriptor, err := loadCodelessApp(prjPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return descriptor
}

// installCodeless builds a codeless application jar and installs it over HTTP: into the sandbox linked to the project
// (starting it in detached mode when needed) or, without a linked sandbox, to the active remote.
func installCodeless(c *cli.Context) error {
	// validate the project before any sandbox prompt
	descriptor := mustLoadCodelessApp(".")

	projectData := ensureCodelessProjectData(c)
	if projectData == nil {
		return nil
	}

	sandboxExists := sandbox.Exists(projectData.Sandbox)
	if sandboxExists {
		ensureRemoteIsSandbox(projectData.Sandbox)
	}

	jarPath := buildCodelessJar(".", descriptor)
	fmt.Fprintln(os.Stderr, "")

	if sandboxExists && !c.Bool("skip-start") {
		if !sandbox.AskToStartSandboxDetached(c, projectData.Sandbox) {
			fmt.Fprintf(os.Stderr, "Sandbox '%s' is not running. Start it and run 'enonic project install' again, "+
				"or install the application manually:\n  enonic app install --file %s\n", projectData.Sandbox, jarPath)
			return nil
		}
		waitForXpReady(c, projectData.Sandbox, XP_READY_TIMEOUT)
	}

	if sandboxExists {
		fmt.Fprintf(os.Stderr, "Installing to sandbox '%s'...\n", projectData.Sandbox)
	} else {
		fmt.Fprintf(os.Stderr, "No sandbox linked to the project, installing to the active remote (%s)...\n", remote.GetActiveRemote().Url.String())
		fmt.Fprintln(os.Stderr, "Run 'enonic project sandbox <name>' to install to a sandbox instead.")
	}
	return app.InstallExitError(app.InstallFromFile(c, jarPath))
}

// ensureRemoteIsSandbox exits when the active remote is not the management endpoint of a local sandbox: the
// application is installed over HTTP to the active remote, so with another remote it would go elsewhere than the
// sandbox the project is linked to, which was just started for it
func ensureRemoteIsSandbox(sandboxName string) {
	activeUrl := &remote.GetActiveRemote().Url.URL
	if isLocalSandboxUrl(activeUrl) {
		return
	}
	fmt.Fprintf(os.Stderr, "Sandbox '%s' is linked to the project, but the active remote is %s: the application would be "+
		"installed there, not into the sandbox.\nSwitch the active remote to %s, where a local sandbox listens, and run "+
		"'enonic project install' again.\n", sandboxName, activeUrl.Redacted(), remote.DEFAULT_REMOTE_URL)
	os.Exit(1)
}

// isLocalSandboxUrl reports whether the url is the management endpoint of a sandbox on this machine: a local host on
// the management port, which a sandbox always listens on
func isLocalSandboxUrl(u *url.URL) bool {
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
	default:
		return false
	}
	return u.Port() == fmt.Sprint(common.MGMT_PORT)
}
