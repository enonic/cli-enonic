package project

import (
	"bufio"
	"bytes"
	"cli-enonic/internal/app/commands/common"
	"cli-enonic/internal/app/commands/sandbox"
	"cli-enonic/internal/app/util"
	"encoding/json"
	stdErrors "errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Masterminds/semver"
	"github.com/otiai10/copy"
	"github.com/pkg/browser"
	"github.com/pkg/errors"
	"github.com/urfave/cli"
	"gopkg.in/src-d/go-git.v4"
	"gopkg.in/src-d/go-git.v4/config"
	"gopkg.in/src-d/go-git.v4/plumbing"
	"gopkg.in/src-d/go-git.v4/plumbing/transport"
	"gopkg.in/src-d/go-git.v4/plumbing/transport/http"
)

var GITHUB_REPO_TPL = "https://github.com/%s/%s.git"
var STARTER_LIST_TPL = "%s (%s)"
var DEFAULT_NAME = "com.example.myproject"

// application name: [a-zA-Z0-9_] segments separated by periods (the XP and gradle plugin rule), min 3 characters
var appNameRegex = regexp.MustCompile("^[a-zA-Z0-9_]+(\\.[a-zA-Z0-9_]+)*$")

const MIN_APP_NAME_LENGTH = 3

const DESCRIPTOR_KIND_KEY = "kind"
const DESCRIPTOR_NAME_KEY = "name"
const DESCRIPTOR_VERSION_KEY = "version"

var DEFAULT_VERSION = "1.0.0-SNAPSHOT"
var UPSTREAM_NAME = "origin"
var MARKET_STARTERS_REQUEST = `{
  market {
    query(
      query: "type='com.enonic.app.market:starter'"
      sort: "_manualOrderValue desc"
    ) {
      displayName
      ... on com_enonic_app_market_Starter {
        data {
          ... on com_enonic_app_market_Starter_Data {
			shortDescription
			documentationUrl
            gitUrl
            version {
              supportedVersions
			  versionNumber
              gitTag
            }
          }
        }
      }
    }
  }
}`
var MARKET_DOCS_QUERY_TPL = "data.gitUrl='%s'"
var MARKET_DOCS_REQUEST = `query($query: String!){
  market {
    query(
      query: $query
    ) {
      displayName
      ... on com_enonic_app_market_Starter {
        data {
          ... on com_enonic_app_market_Starter_Data {
            documentationUrl
            gitUrl
            version {
              supportedVersions
            }
          }
        }
      }
    }
  }
}`

var Create = cli.Command{
	Name:      "create",
	Usage:     "Create a new Enonic project",
	ArgsUsage: "<project name>",
	Flags: []cli.Flag{
		cli.StringFlag{
			Name:  "branch, b",
			Usage: "Branch to checkout.",
		},
		cli.StringFlag{
			Name:  "checkout, c",
			Usage: "Commit hash to checkout.",
		},
		cli.StringFlag{
			Name:  "destination, dest, d",
			Usage: "Destination path.",
		},
		cli.StringFlag{
			Name:  "repository, repo, r",
			Usage: "Repository path. Format: <enonic repo> or <organisation>/<repo> or <full repo url>",
		},
		cli.StringFlag{
			Name:  "version, ver, v",
			Usage: "Version number. Format: 1.0.0-SNAPSHOT",
		},
		cli.StringFlag{
			Name:  "name, n",
			Usage: "Application name.",
		},
		cli.StringFlag{
			Name:  "sandbox, sb, s",
			Usage: "Sandbox name",
		},
		cli.BoolFlag{
			Name:  "prod",
			Usage: "Run Enonic XP distribution in non-development mode",
		},
		cli.BoolFlag{
			Name:  "skip-start",
			Usage: "Don't ask to start sandbox after creating the project",
		},
		common.FORCE_FLAG,
	},
	Action: func(c *cli.Context) error {

		project, newBox := ProjectCreateWizard(c, false)

		if newBox && !c.Bool("skip-start") {
			sandbox.AskToStartSandbox(c, project.Sandbox)
		}
		return nil
	},
}

func ProjectCreateWizard(c *cli.Context, simplified bool) (*common.ProjectData, bool) {
	fmt.Fprint(os.Stderr, "\n")

	branch := c.String("branch")
	hash := c.String("checkout")

	var (
		name    string
		dest    string
		version string
	)
	if c.NArg() > 0 {
		name = c.Args().First()
	}
	if simplified {
		version = DEFAULT_VERSION
	}
	gitUrl, starter := ensureGitRepositoryUri(c, &hash, &branch)
	name = ensureNameArg(c, name)
	dest = ensureDestination(c, name, simplified)

	var user, pass string
	if authString := c.String("auth"); authString != "" {
		user, pass = common.EnsureAuth(authString, common.IsForceMode(c))
	}

	fmt.Fprintln(os.Stderr, "\nInitializing project...")
	cloneAndProcessRepo(gitUrl, dest, user, pass, branch, hash)
	fmt.Fprint(os.Stderr, "\n")

	// the project kind is only known once the starter is cloned
	isCodeless := common.IsCodelessProject(dest)
	version = ensureVersion(c, version)
	if isCodeless {
		// the name and the version go to the application descriptor; XP reads the version as a semantic version
		descriptorFile := common.FindAppDescriptorFile(dest)
		err := setAppDescriptorName(descriptorFile, strings.ToLower(name))
		util.Fatal(err, "Could not set application name in "+common.APP_DESCRIPTOR_FILES[0]+": ")
		semanticVersion, err := common.ToSemanticVersion(version)
		util.Fatal(err, "Could not set application version in "+common.APP_DESCRIPTOR_FILES[0]+": ")
		err = setAppDescriptorVersion(descriptorFile, semanticVersion)
		util.Fatal(err, "Could not set application version in "+common.APP_DESCRIPTOR_FILES[0]+": ")
	} else {
		propsFile := filepath.Join(dest, "gradle.properties")
		processGradleProperties(propsFile, strings.ToLower(name), version)
	}

	absDest, err := filepath.Abs(dest)
	util.Fatal(err, "Error creating project")

	sandboxName := c.String("sandbox")
	noBoxMessage := "A sandbox is required for your project, create one"
	if isCodeless {
		noBoxMessage = "Do you want to create a sandbox for your project"
	}
	pData, newBox := ensureProjectData(c, dest, sandboxName, noBoxMessage, isCodeless)

	if pData == nil || pData.Sandbox == "" {
		fmt.Fprintf(os.Stdout, "\nProject created in '%s'\n", absDest)
	} else {
		fmt.Fprintf(os.Stdout, "Project created in '%s' and linked to '%s'\n", absDest, pData.Sandbox)
	}
	fmt.Fprint(os.Stderr, "\n")

	if starter == nil {
		// see if we have docs for that url
		starter = lookupStarterDocs(c, gitUrl)
	}

	if starter != nil {
		if !common.IsForceMode(c) && util.PromptBool(fmt.Sprintf("Open %s docs in the browser", starter.DisplayName), false) {
			err := browser.OpenURL(starter.Data.DocumentationUrl)
			util.Warn(err, "Could not open documentation at: "+starter.Data.DocumentationUrl)
		} else {
			fmt.Fprintf(os.Stderr, "%s docs: %s\n", starter.DisplayName, starter.Data.DocumentationUrl)
		}
	}

	fmt.Print("\nYour new Enonic application has been successfully bootstrapped. Deploy it by running:\n\n")

	if isCodeless {
		fmt.Fprintf(os.Stderr, util.FormatImportant("cd %s\nenonic project install\n\n"), dest)
	} else {
		fmt.Fprintf(os.Stderr, util.FormatImportant("cd %s\nenonic dev\n\n"), dest)
	}

	return pData, newBox
}

// setAppDescriptorName sets the top-level `name` in the application descriptor: an existing `name` line is
// replaced, otherwise the line is inserted right after `kind`.
func setAppDescriptorName(file, name string) error {
	return setAppDescriptorField(file, DESCRIPTOR_NAME_KEY, name, DESCRIPTOR_KIND_KEY)
}

// setAppDescriptorVersion sets the top-level `version` in the application descriptor: an existing `version` line is
// replaced, otherwise the line is inserted right after `name`, or after `kind` when there is no `name`.
func setAppDescriptorVersion(file, version string) error {
	return setAppDescriptorField(file, DESCRIPTOR_VERSION_KEY, version, DESCRIPTOR_NAME_KEY, DESCRIPTOR_KIND_KEY)
}

func descriptorLineRegex(key string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(key) + `\s*:`)
}

// setAppDescriptorField sets a top-level scalar field in the application descriptor, keeping the rest of the file
// (comments, quoting, line endings) untouched. An existing line of the key is replaced, otherwise the line is
// inserted right after the first of the `after` keys present in the file, or at the top of the document when none is.
func setAppDescriptorField(file, key, value string, after ...string) error {
	if file == "" {
		return fmt.Errorf("application descriptor not found")
	}
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	prefix := ""
	if bytes.HasPrefix(data, []byte("\xEF\xBB\xBF")) {
		prefix = "\xEF\xBB\xBF"
		data = data[3:]
	}
	eol := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		eol = "\r\n"
	}

	lines := strings.Split(string(data), eol)
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	fieldLine := fmt.Sprintf("%s: %q", key, value)
	keyRegex := descriptorLineRegex(key)
	replaced := false
	for i, line := range lines {
		if keyRegex.MatchString(line) {
			lines[i] = fieldLine
			replaced = true
			break
		}
	}
	if !replaced {
		insertAt := 0
		if len(lines) > 0 && strings.TrimRight(lines[0], " \t") == "---" {
			insertAt = 1
		}
	afterKeys:
		for _, afterKey := range after {
			afterRegex := descriptorLineRegex(afterKey)
			for i, line := range lines {
				if afterRegex.MatchString(line) {
					insertAt = i + 1
					break afterKeys
				}
			}
		}
		lines = append(lines[:insertAt], append([]string{fieldLine}, lines[insertAt:]...)...)
	}

	return os.WriteFile(file, []byte(prefix+strings.Join(lines, eol)+eol), info.Mode())
}

func ensureVersion(c *cli.Context, version string) string {
	force := common.IsForceMode(c)
	if flagVersion := c.String("version"); flagVersion != "" {
		// flag overrides the argument
		version = flagVersion
	}
	var versionValidator = func(val interface{}) error {
		str := val.(string)
		if _, err := semver.NewVersion(str); err != nil {
			if force {
				// assume DEFAULT_VERSION in non-interactive mode instead of error
				if str == "" {
					fmt.Fprintf(os.Stderr, "Version was not supplied. Using default: %s\n", DEFAULT_VERSION)
				} else {
					fmt.Fprintf(os.Stderr, "Version '%s' is not valid. Using default: %s\n", str, DEFAULT_VERSION)
				}
				return nil
			}
			return errors.Errorf("Version '%s' is not valid: ", str)
		}
		return nil
	}

	version = util.PromptString("Project version", version, DEFAULT_VERSION, versionValidator)
	if !force || version != "" {
		return version
	} else {
		return DEFAULT_VERSION
	}
}

func ensureDestination(c *cli.Context, name string, simplified bool) string {
	force := common.IsForceMode(c)
	defaultDest := destFromName(name)
	var dest string
	if flagDest := c.String("destination"); flagDest != "" {
		// flag overrides the argument
		dest = flagDest
	} else if simplified {
		dest = defaultDest
	}

	var destValidator func(val interface{}) error
	destValidator = func(val interface{}) error {
		str := val.(string)
		if val == "" || len(strings.TrimSpace(str)) < 2 {
			if force {
				fmt.Fprintf(os.Stderr, "Destination was not supplied. Using default: %s\n", defaultDest)
				return destValidator(defaultDest)
			}
			return errors.New("Destination folder must be at least 2 characters long: ")
		} else if stat, err := os.Stat(str); stat != nil {
			if force {
				fmt.Fprintf(os.Stderr, "Destination folder '%s' already exists.\n", str)
				os.Exit(1)
			}
			return errors.Errorf("Destination folder '%s' already exists: ", str)
		} else if os.IsNotExist(err) {
			return nil
		} else if err != nil {
			if force {
				fmt.Fprintf(os.Stderr, "Folder '%s' could not be created: %s\n", str, err.Error())
				os.Exit(1)
			}
			return errors.Errorf("Folder '%s' could not be created: ", str)
		}
		return nil
	}

	userDest := util.PromptString("Destination folder", dest, defaultDest, destValidator)
	if !force || userDest != "" {
		return userDest
	} else {
		return defaultDest
	}
}

func destFromName(name string) string {
	if len(strings.TrimSpace(name)) == 0 {
		return ""
	}
	var dest string
	lastDotIndex := strings.LastIndex(name, ".")
	if lastDotIndex >= 0 {
		dest = name[lastDotIndex+1:]
	} else {
		dest = name
	}
	return dest
}

func ensureNameArg(c *cli.Context, name string) string {
	force := common.IsForceMode(c)
	if flagName := c.String("name"); flagName != "" {
		// flag overrides the argument
		name = flagName
	}
	var useDefault bool

	var nameValidator = func(val interface{}) error {
		str := val.(string)
		if len(str) < MIN_APP_NAME_LENGTH || !appNameRegex.MatchString(str) {
			if force {
				if str == "" {
					fmt.Fprintf(os.Stderr, "Name was not supplied. Using default: %s\n", DEFAULT_NAME)
				} else {
					fmt.Fprintf(os.Stderr, "Name '%s' is not valid. Using default: %s\n", val, DEFAULT_NAME)
				}
				useDefault = true
				return nil
			}
			return errors.Errorf("Name '%s' is not valid. It must be min %d characters long and consist of letters, digits and underscores [a-zA-Z0-9_] separated by periods, e.g. %s", val, MIN_APP_NAME_LENGTH, DEFAULT_NAME)
		}
		return nil
	}

	projectName := util.PromptString("Project name", name, DEFAULT_NAME, nameValidator)
	if !useDefault && projectName != "" {
		return projectName
	} else {
		return DEFAULT_NAME
	}
}

func processGradleProperties(propsFile, name, version string) {
	file, err := os.OpenFile(propsFile, os.O_RDWR|os.O_SYNC, 0755)
	if err == nil {
		defer file.Close()

		gp := NewGradleProcessor(name, version)
		scn := bufio.NewScanner(file)
		totalSize := 0
		prLines := make([]string, 0)

		for scn.Scan() {
			prLine := gp.processLine(scn.Text())
			prLines = append(prLines, prLine)
		}

		file.Seek(0, 0)
		wrt := bufio.NewWriter(file)
		for _, ln := range prLines {
			written, err := wrt.WriteString(ln + "\n")
			util.Fatal(err, "Error writing to gradle.properties file")
			totalSize += written
		}

		err3 := wrt.Flush()
		util.Fatal(err3, "Error writing to gradle.properties file")

		file.Truncate(int64(totalSize))
	}
}

func ensureGitRepositoryUri(c *cli.Context, hash *string, branch *string) (string, *Starter) {
	var (
		customRepoOption = "Custom repo (e.g. mycompany/myrepo)"
		starterList      []string
		starter          *Starter
	)
	repo := c.String("repository")
	if repo != "" {
		if parsedRepo, err := expandToAbsoluteURL(repo, true); err != nil {
			repo = ""
		} else {
			repo = parsedRepo
		}
	}

	if repo == "" {
		if common.IsForceMode(c) {
			fmt.Fprintln(os.Stderr, "Repository flag can not be empty in non-interactive mode.")
			os.Exit(1)
		}

		starters := fetchStarters(c)
		for _, st := range starters {
			starterList = append(starterList, fmt.Sprintf(STARTER_LIST_TPL, st.DisplayName, st.Data.ShortDescription))
		}

		selectedOption, selectedIdx, err := util.PromptSelect(&util.SelectOptions{
			Message:           "Starter",
			Options:           append(starterList, customRepoOption),
			PageSize:          10,
			StartInSearchMode: true,
		})
		util.Fatal(err, "Could not select starter: ")

		if selectedOption != customRepoOption {
			st := starters[selectedIdx]
			repo = st.Data.GitUrl
			starter = &st
			if *hash == "" && *branch == "" {
				*hash = findLatestHash(&st.Data.Version)
			}
		} else {
			var repoValidator = func(val interface{}) error {
				str := val.(string)
				if str == "" {
					return errors.New("Repository name can not be empty")
				} else if _, err := expandToAbsoluteURL(str, true); err != nil {
					return err
				}
				return nil
			}
			repo = util.PromptString("Custom Git repository (e.g. mycompany/myrepo)", "", "", repoValidator)
		}
		repo, _ = expandToAbsoluteURL(repo, true) // Safe to ignore error cuz it's either was validated or predefined starter
	}

	return repo, starter
}

func expandToAbsoluteURL(repo string, guessShortUrls bool) (string, error) {
	if parsedUrl, err := url.ParseRequestURI(repo); err == nil {
		return parsedUrl.String(), nil
	} else if guessShortUrls {
		repo = strings.TrimSuffix(repo, ".git")
		splitRepo := strings.Split(repo, "/")
		switch len(splitRepo) {
		case 2:
			repo = fmt.Sprintf(GITHUB_REPO_TPL, splitRepo[0], splitRepo[1])
		case 1:
			repo = fmt.Sprintf(GITHUB_REPO_TPL, "enonic", repo)
		}
		return expandToAbsoluteURL(repo, false)
	} else {
		return "", errors.New("Not a valid repository")
	}
}

func findLatestHash(versions *[]StarterVersion) string {
	var (
		latestSemver, maxSemver *semver.Version
		maxHash                 string
		err                     error
	)
	for _, v := range *versions {
		latestSemver, err = semver.NewVersion(v.VersionNumber)
		util.Warn(err, fmt.Sprintf("Could not parse version number: %s", v.VersionNumber))

		if isSupports7(v.SupportedVersions) && (maxSemver == nil || latestSemver.GreaterThan(maxSemver)) {
			maxSemver = latestSemver
			maxHash = v.GitTag
		}
	}
	return maxHash
}

func isSupports7(versions []string) bool {
	var (
		latestSemver, semver7 *semver.Version
		err                   error
	)
	semver7 = semver.MustParse(common.MIN_XP_VERSION)
	for _, ver := range versions {
		latestSemver, err = semver.NewVersion(ver)
		util.Warn(err, fmt.Sprintf("Could not parse version '%s'", ver))

		if !latestSemver.LessThan(semver7) {
			return true
		}
	}
	return false
}

func lookupStarterDocs(c *cli.Context, repo string) *Starter {

	gitUrl := strings.TrimSuffix(repo, ".git")
	body := new(bytes.Buffer)
	params := map[string]interface{}{
		"query": MARKET_DOCS_REQUEST,
		"variables": map[string]string{
			"query": fmt.Sprintf(MARKET_DOCS_QUERY_TPL, gitUrl),
		},
	}
	json.NewEncoder(body).Encode(params)

	req := common.CreateRequest(c, "POST", common.MARKET_URL, body)
	res, err := common.SendRequestCustom(c, req, "", 1)
	if err != nil {
		return nil
	}

	var result common.MarketResponse[Starter]
	common.ParseResponse(res, &result)

	starters := result.Data.Market.Query
	if len(starters) == 1 {
		return &starters[0]
	} else {
		return nil
	}
}

func fetchStarters(c *cli.Context) []Starter {
	body := new(bytes.Buffer)
	params := map[string]string{
		"query": MARKET_STARTERS_REQUEST,
	}
	json.NewEncoder(body).Encode(params)

	req := common.CreateRequest(c, "POST", common.MARKET_URL, body)
	res, err := common.SendRequestCustom(c, req, "Loading starters from Enonic Market", 1)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error, check your internet connection.")
		return []Starter{}
	}

	var result common.MarketResponse[Starter]
	common.ParseResponse(res, &result)

	fmt.Fprintln(os.Stderr, "Done.")
	return result.Data.Market.Query
}

func cloneAndProcessRepo(gitUrl, dest, user, pass, branch, hash string) {
	tempDest := filepath.Join(dest, ".InitAppTemporaryDirectory")
	gitClone(gitUrl, tempDest, user, pass, branch, hash)
	clearGitData(tempDest)
	copy.Copy(tempDest, dest)
	os.RemoveAll(tempDest)
}

func gitClone(url, dest, user, pass, branch, hash string) {
	var auth *http.BasicAuth
	if user != "" || pass != "" {
		auth = &http.BasicAuth{
			Username: user,
			Password: pass,
		}
	}

	repo, err := cloneRepository(url, dest, auth, branch == "" && hash == "")
	util.Fatal(err, fmt.Sprintf("Could not connect to a remote repository '%s':", url))

	if branch != "" || hash != "" {

		if err2 := repo.Fetch(&git.FetchOptions{
			RemoteName: UPSTREAM_NAME,
			RefSpecs:   []config.RefSpec{"+refs/*:refs/*"},
		}); err2 != nil && err2.Error() != git.NoErrAlreadyUpToDate.Error() {
			fmt.Fprintf(os.Stderr, "Could not fetch remote repo: %s", err2.Error())
			os.Exit(1)
		}

		tree, err := repo.Worktree()
		util.Fatal(err, "Could not get repo tree")

		err3 := tree.Checkout(getCheckoutOpts(repo, hash, branch))
		util.Fatal(err3, fmt.Sprintf("Could not checkout hash [%s] and branch [%s]:", hash, branch))
	}
}

func cloneRepository(url, dest string, auth *http.BasicAuth, allowEmptyRemote bool) (*git.Repository, error) {
	destHadContent := destinationHadContent(dest)

	repo, err := git.PlainClone(dest, false, &git.CloneOptions{
		Auth:       auth,
		URL:        url,
		Progress:   os.Stderr,
		RemoteName: UPSTREAM_NAME,
	})
	if allowEmptyRemote && isEmptyRemoteCloneError(err) {
		if destHadContent {
			return nil, fmt.Errorf("empty remote repository detected, but destination directory %s already contains content: %w", dest, err)
		}

		repo, err = git.PlainInit(dest, false)
		if err != nil {
			var openErr error
			repo, openErr = git.PlainOpen(dest)
			if openErr != nil {
				return nil, fmt.Errorf("empty remote repository detected; failed to initialize/open local repository at %s (plain init error: %v; plain open error: %w)", dest, err, openErr)
			}
		}
		_, err = repo.CreateRemote(&config.RemoteConfig{
			Name: UPSTREAM_NAME,
			URLs: []string{url},
		})
		if stdErrors.Is(err, git.ErrRemoteExists) {
			remote, remoteErr := repo.Remote(UPSTREAM_NAME)
			if remoteErr != nil {
				return nil, fmt.Errorf("empty remote repository detected; remote '%s' already exists but could not be read: %w", UPSTREAM_NAME, remoteErr)
			}
			if !containsURL(remote.Config().URLs, url) {
				return nil, fmt.Errorf("empty remote repository detected; existing remote '%s' URL mismatch: expected %s, got %s", UPSTREAM_NAME, url, strings.Join(remote.Config().URLs, ", "))
			}
		} else if err != nil {
			return nil, fmt.Errorf("empty remote repository detected; failed to configure remote '%s': %w", UPSTREAM_NAME, err)
		}
		return repo, nil
	}
	return repo, err
}

func destinationHadContent(dest string) bool {
	info, err := os.Stat(dest)
	if err != nil {
		return false
	}

	if !info.IsDir() {
		return true
	}

	entries, err := os.ReadDir(dest)
	if err != nil {
		return false
	}
	return len(entries) > 0
}

func isEmptyRemoteCloneError(err error) bool {
	return err != nil &&
		(stdErrors.Is(err, transport.ErrEmptyRemoteRepository) || stdErrors.Is(err, plumbing.ErrReferenceNotFound))
}

func containsURL(urls []string, target string) bool {
	for _, url := range urls {
		if url == target {
			return true
		}
	}
	return false
}

func getCheckoutOpts(repo *git.Repository, hash, branch string) *git.CheckoutOptions {
	if hash != "" {
		// verify hash exists
		if _, err := repo.CommitObject(plumbing.NewHash(hash)); err != nil {
			fmt.Fprintf(os.Stderr, "Could not find commit with hash %s: %s\n", hash, err.Error())
			os.Exit(1)
		}

		return &git.CheckoutOptions{
			Hash: plumbing.NewHash(hash),
		}
	}
	if branch != "" {
		// verify branch exists
		if exist, err := isRemoteBranchExist(repo, branch); !exist {
			fmt.Fprintf(os.Stderr, "Could not find branch %s: %v\n", branch, err)
			os.Exit(1)
		}

		return &git.CheckoutOptions{
			Branch: plumbing.NewBranchReferenceName(branch),
		}
	}
	return &git.CheckoutOptions{}
}

func isRemoteBranchExist(repo *git.Repository, branch string) (bool, error) {
	origin, err := repo.Remote(UPSTREAM_NAME)
	if err != nil {
		return false, err
	}

	refs, err := origin.List(&git.ListOptions{})
	if err != nil {
		return false, err
	}

	for _, ref := range refs {
		if ref.Name().IsBranch() && ref.Name().Short() == branch {
			return true, nil
		}
	}

	return false, nil
}

func clearGitData(dest string) {
	os.RemoveAll(filepath.Join(dest, ".git"))
	os.RemoveAll(filepath.Join(dest, ".github"))
}

type StarterVersion struct {
	SupportedVersions []string
	GitTag            string
	VersionNumber     string
}

type Starter struct {
	DisplayName string
	Data        struct {
		GitUrl           string
		ShortDescription string
		DocumentationUrl string
		Version          []StarterVersion
	}
}
