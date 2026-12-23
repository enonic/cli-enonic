package project

import (
	"archive/zip"
	"cli-enonic/internal/app/commands/common"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeProject creates a project folder with the given files. Keys use forward slashes; a key ending
// with "/" creates an empty directory.
func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	prjPath := t.TempDir()
	for name, content := range files {
		path := filepath.Join(prjPath, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return prjPath
}

// packProject builds the jar of the project and returns the entry names in order and their contents.
func packProject(t *testing.T, prjPath string) ([]string, map[string]string) {
	t.Helper()
	jarPath := filepath.Join(t.TempDir(), "build", "libs", "app.jar")
	if err := writeCodelessJar(prjPath, jarPath); err != nil {
		t.Fatalf("writeCodelessJar failed: %v", err)
	}

	reader, err := zip.OpenReader(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	names := make([]string, 0, len(reader.File))
	entries := make(map[string]string)
	for _, f := range reader.File {
		if _, exists := entries[f.Name]; exists {
			t.Fatalf("duplicate entry '%s'", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, f.Name)
		entries[f.Name] = string(data)
	}
	return names, entries
}

func assertNames(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("expected entries %v, got %v", want, got)
	}
}

const minimalDescriptor = "kind: \"Application\"\nname: \"com.example.myapp\"\nversion: \"1.0.0\"\nminSystemVersion: \"8.2.0\"\n"
const minimalCms = "kind: \"CMS\"\n"

func TestWriteCodelessJar_MinimalLayout(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml":  minimalDescriptor,
		"cms/cms.yaml": minimalCms,
	})
	names, entries := packProject(t, prjPath)

	assertNames(t, names, []string{"enonic.yaml", "cms/", "cms/cms.yaml"})
	if entries["enonic.yaml"] != minimalDescriptor {
		t.Errorf("unexpected enonic.yaml content %q", entries["enonic.yaml"])
	}
	if entries["cms/cms.yaml"] != minimalCms {
		t.Errorf("unexpected cms/cms.yaml content %q", entries["cms/cms.yaml"])
	}
	// a jar without a manifest is a codeless application for XP: the descriptor stands in for the manifest
	if _, ok := entries["META-INF/MANIFEST.MF"]; ok {
		t.Error("the jar must not contain a manifest")
	}
	if names[0] != "enonic.yaml" {
		t.Errorf("the descriptor must be the first entry, got %s", names[0])
	}
}

func TestWriteCodelessJar_IncludesIcon(t *testing.T) {
	icon := "<svg/>"
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml":  minimalDescriptor,
		"enonic.svg":   icon,
		"cms/cms.yaml": minimalCms,
	})
	names, entries := packProject(t, prjPath)

	assertNames(t, names, []string{"enonic.yaml", "enonic.svg", "cms/", "cms/cms.yaml"})
	if entries["enonic.svg"] != icon {
		t.Errorf("unexpected enonic.svg content %q", entries["enonic.svg"])
	}
}

func TestWriteCodelessJar_NestedCmsTree(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml":                            minimalDescriptor,
		"cms/cms.yaml":                           minimalCms,
		"cms/content-types/article/article.yaml": "kind: \"ContentType\"\n",
		"cms/content-types/article/article.svg":  "<svg/>",
		"cms/mixins/":                            "",
	})
	names, _ := packProject(t, prjPath)

	assertNames(t, names, []string{
		"enonic.yaml", "cms/", "cms/cms.yaml",
		"cms/content-types/", "cms/content-types/article/",
		"cms/content-types/article/article.svg", "cms/content-types/article/article.yaml",
	})
	for _, name := range names {
		if strings.Contains(name, "\\") {
			t.Errorf("entry '%s' must use forward slashes", name)
		}
	}
}

// only the resources XP serves for a codeless application are packaged: a jar without a manifest shipping anything
// else is rejected by XP
func TestWriteCodelessJar_PacksOnlySchemaResources(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml":                                minimalDescriptor,
		"enonic.svg":                                 "<svg/>",
		"cms/cms.yaml":                               minimalCms,
		"cms/style/style.yaml":                       "kind: \"Style\"\n",
		"cms/content-types/article/article.yaml":     "kind: \"ContentType\"\n",
		"cms/content-types/article/article.png":      "png",
		"cms/mixins/address.yml":                     "kind: \"Mixin\"\n",
		"cms/parts/hero.yaml":                        "kind: \"Part\"\n",
		"cms/parts/hero.svg":                         "<svg/>",
		"cms/i18n/phrases/phrases_en.properties":     "title=Title",
		"cms/.gitkeep":                               "",
		"cms/layouts/.gitkeep":                       "",
		"cms/README.md":                              "# readme",
		"cms/README.yaml":                            "notes", // yaml outside a schema folder
		"cms/site.json":                              "{}",
		"cms/content-types/article/other.yaml":       "misnamed", // not named after its folder
		"cms/content-types/article/icon.png":         "png",
		"cms/content-types/article/notes.txt":        "notes",
		"cms/content-types/article/article.yaml.bak": "backup",
		"cms/layouts/two-column.svg":                 "<svg/>", // layouts have no icons
		"cms/x-data/extra.yaml":                      "kind: \"XData\"\n",
	})
	names, _ := packProject(t, prjPath)

	assertNames(t, names, []string{
		"enonic.yaml", "enonic.svg", "cms/", "cms/cms.yaml",
		"cms/content-types/", "cms/content-types/article/",
		"cms/content-types/article/article.png", "cms/content-types/article/article.yaml",
		"cms/i18n/", "cms/i18n/phrases/", "cms/i18n/phrases/phrases_en.properties",
		"cms/mixins/", "cms/mixins/address.yml",
		"cms/parts/", "cms/parts/hero.svg", "cms/parts/hero.yaml",
		"cms/style/", "cms/style/style.yaml",
	})
}

// the jar XP's ApplicationServiceTest installs as a codeless application: descriptor, icon, cms descriptor and a
// content type, nothing else and no manifest
func TestWriteCodelessJar_CodelessApplication(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml":                   "kind: \"Application\"\nname: \"codelessapp\"\nversion: \"1.0.0\"\nminSystemVersion: \"8.2.0\"\ntitle: \"Codeless\"\n",
		"enonic.svg":                    "<svg>codeless</svg>",
		"cms/cms.yaml":                  "kind: \"CMS\"",
		"cms/content-types/mytype.yaml": "kind: \"ContentType\"\nsuperType: \"base:structured\"\ntitle: \"My type\"\n",
	})
	names, _ := packProject(t, prjPath)

	assertNames(t, names, []string{
		"enonic.yaml", "enonic.svg", "cms/", "cms/cms.yaml", "cms/content-types/", "cms/content-types/mytype.yaml",
	})
	for _, name := range names {
		if !strings.HasSuffix(name, "/") && !common.IsSchemaResourcePath(name) {
			t.Errorf("entry %q is not served by XP without a bundle", name)
		}
	}
}

func TestWriteCodelessJar_SkipsEmptyFolders(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml":                            minimalDescriptor,
		"cms/cms.yaml":                           minimalCms,
		"cms/mixins/a/":                          "", // empty folder lexically before a file of the same level
		"cms/mixins/b.yaml":                      "kind: \"Mixin\"\n",
		"cms/content-types/article/article.yaml": "kind: \"ContentType\"\n", // packaged file only in a subfolder
		"cms/empty/":                             "",
		"cms/x-data/deep/.gitkeep":               "", // nested folders with no packaged file
		"cms/x-data/README.md":                   "# readme",
	})
	names, _ := packProject(t, prjPath)

	assertNames(t, names, []string{
		"enonic.yaml", "cms/", "cms/cms.yaml",
		"cms/content-types/", "cms/content-types/article/", "cms/content-types/article/article.yaml",
		"cms/mixins/", "cms/mixins/b.yaml",
	})
}

func TestParentDirs(t *testing.T) {
	cases := map[string][]string{
		"cms/cms.yaml":             {"cms/"},
		"cms/parts/hero/hero.yaml": {"cms/parts/hero/", "cms/parts/", "cms/"},
		"enonic.yaml":              nil,
	}
	for name, want := range cases {
		if got := parentDirs(name); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("parentDirs(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestWriteCodelessJar_ExcludesProjectFiles(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml":          minimalDescriptor,
		"cms/cms.yaml":         minimalCms,
		"README.md":            "# readme",
		".enonic":              "sandbox = \"box\"\n",
		".git/HEAD":            "ref: refs/heads/master",
		"build/libs/old.jar":   "old",
		"gradle.properties":    "version = 1.0.0",
		"src/main/js/index.js": "",
		"other.yaml":           "kind: \"Other\"\n",
		"icon.svg":             "<svg/>",
		"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\r\nBundle-SymbolicName: other\r\n\r\n",
	})
	names, _ := packProject(t, prjPath)

	// a manifest of the project is not packaged either: with one the jar would be installed as a bundle
	assertNames(t, names, []string{"enonic.yaml", "cms/", "cms/cms.yaml"})
}

func TestWriteCodelessJar_UsesYmlDescriptor(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yml":   minimalDescriptor,
		"cms/cms.yaml": minimalCms,
	})
	names, _ := packProject(t, prjPath)

	assertNames(t, names, []string{"enonic.yml", "cms/", "cms/cms.yaml"})
}

func TestWriteCodelessJar_PrefersYamlOverYml(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml":  minimalDescriptor,
		"enonic.yml":   "kind: \"Application\"\nname: \"com.example.other\"\n",
		"cms/cms.yaml": minimalCms,
	})
	names, entries := packProject(t, prjPath)

	assertNames(t, names, []string{"enonic.yaml", "cms/", "cms/cms.yaml"})
	if entries["enonic.yaml"] != minimalDescriptor {
		t.Errorf("unexpected enonic.yaml content %q", entries["enonic.yaml"])
	}
}

func TestWriteCodelessJar_AcceptsCmsYml(t *testing.T) {
	prjPath := writeProject(t, map[string]string{
		"enonic.yaml": minimalDescriptor,
		"cms/cms.yml": minimalCms,
	})
	names, _ := packProject(t, prjPath)

	assertNames(t, names, []string{"enonic.yaml", "cms/", "cms/cms.yml"})
}

func TestWriteCodelessJar_Errors(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"missing cms dir", map[string]string{"enonic.yaml": minimalDescriptor}, "cms/cms.yaml is required"},
		{"missing cms descriptor", map[string]string{
			"enonic.yaml":                minimalDescriptor,
			"cms/content-types/a/a.yaml": "",
			"cms/content-types/cms.yaml": "misplaced",
			"cms/cms.yaml.txt":           "wrong extension",
		}, "cms/cms.yaml is required"},
		{"missing descriptor", map[string]string{"cms/cms.yaml": minimalCms}, "enonic.yaml not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prjPath := writeProject(t, tc.files)
			jarPath := filepath.Join(t.TempDir(), "app.jar")
			err := writeCodelessJar(prjPath, jarPath)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func TestIsLocalSandboxUrl(t *testing.T) {
	cases := map[string]bool{
		"http://localhost:4848":           true,
		"http://127.0.0.1:4848/":          true,
		"http://[::1]:4848":               true,
		"https://LOCALHOST:4848/path":     true,
		"http://localhost":                false,
		"http://localhost:8080":           false,
		"https://xp.example.com:4848":     false,
		"https://prod.example.com/manage": false,
	}
	for raw, want := range cases {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := isLocalSandboxUrl(u); got != want {
			t.Errorf("%s: got %v, want %v", raw, got, want)
		}
	}
}

func TestLoadCodelessApp(t *testing.T) {
	descriptorWithName := func(name string) string {
		return "kind: \"Application\"\nname: \"" + name + "\"\nversion: \"1.0.0\"\nminSystemVersion: \"8.2.0\"\n"
	}
	descriptorWithVersions := func(version, min, max string) string {
		d := "kind: \"Application\"\nname: \"com.example.myapp\"\n"
		if version != "" {
			d += "version: \"" + version + "\"\n"
		}
		if min != "" {
			d += "minSystemVersion: \"" + min + "\"\n"
		}
		if max != "" {
			d += "maxSystemVersion: \"" + max + "\"\n"
		}
		return d
	}
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"valid", map[string]string{"enonic.yaml": minimalDescriptor, "cms/cms.yaml": minimalCms}, ""},
		{"valid underscore and upper case", map[string]string{"enonic.yaml": descriptorWithName("com.Example.my_app"), "cms/cms.yaml": minimalCms}, ""},
		{"missing name", map[string]string{"enonic.yaml": "kind: \"Application\"\nversion: \"1.0.0\"\nminSystemVersion: \"8.2.0\"\n", "cms/cms.yaml": minimalCms}, "application name is missing"},
		{"missing version", map[string]string{"enonic.yaml": descriptorWithVersions("", "8.2.0", ""), "cms/cms.yaml": minimalCms}, "application version is missing"},
		{"missing min system version", map[string]string{"enonic.yaml": descriptorWithVersions("1.0.0", "", ""), "cms/cms.yaml": minimalCms}, "minSystemVersion is missing"},
		{"semantic pre-release", map[string]string{"enonic.yaml": descriptorWithVersions("1.0.0-SNAPSHOT", "8.2.0", ""), "cms/cms.yaml": minimalCms}, ""},
		{"osgi qualifier", map[string]string{"enonic.yaml": descriptorWithVersions("1.0.0.SNAPSHOT", "8.2.0", ""), "cms/cms.yaml": minimalCms}, "invalid version '1.0.0.SNAPSHOT'"},
		{"short version", map[string]string{"enonic.yaml": descriptorWithVersions("1.0", "8.2.0", ""), "cms/cms.yaml": minimalCms}, "invalid version '1.0'"},
		{"system versions", map[string]string{"enonic.yaml": descriptorWithVersions("1.0.0", "8.2.0", "9.0.0"), "cms/cms.yaml": minimalCms}, ""},
		{"invalid min system version", map[string]string{"enonic.yaml": descriptorWithVersions("1.0.0", "8.x", ""), "cms/cms.yaml": minimalCms}, "invalid minSystemVersion"},
		{"min system version below codeless support", map[string]string{"enonic.yaml": descriptorWithVersions("1.0.0", "8.0.4", ""), "cms/cms.yaml": minimalCms}, "lower than 8.2.0"},
		{"empty system version range", map[string]string{"enonic.yaml": descriptorWithVersions("1.0.0", "9.0.0", "8.2.0"), "cms/cms.yaml": minimalCms}, "must be lower than maxSystemVersion"},
		{"dash", map[string]string{"enonic.yaml": descriptorWithName("com-example"), "cms/cms.yaml": minimalCms}, "is not valid"},
		{"leading dot", map[string]string{"enonic.yaml": descriptorWithName(".com"), "cms/cms.yaml": minimalCms}, "is not valid"},
		{"double dot", map[string]string{"enonic.yaml": descriptorWithName("com..x"), "cms/cms.yaml": minimalCms}, "is not valid"},
		{"trailing dot", map[string]string{"enonic.yaml": descriptorWithName("com."), "cms/cms.yaml": minimalCms}, "is not valid"},
		{"too long", map[string]string{"enonic.yaml": descriptorWithName(strings.Repeat("a", 64)), "cms/cms.yaml": minimalCms}, "is too long"},
		{"unknown field", map[string]string{"enonic.yaml": minimalDescriptor + "type: \"Static\"\n", "cms/cms.yaml": minimalCms}, "type"},
		{"missing cms", map[string]string{"enonic.yaml": minimalDescriptor}, "cms/cms.yaml is required"},
		{"no descriptor", map[string]string{"cms/cms.yaml": minimalCms}, "enonic.yaml not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prjPath := writeProject(t, tc.files)
			descriptor, err := loadCodelessApp(prjPath)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if descriptor == nil || descriptor.Name == "" {
					t.Fatalf("expected a descriptor with a name, got %+v", descriptor)
				}
				return
			}
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func TestCodelessJarPath(t *testing.T) {
	got := codelessJarPath("prj", "com.example.myapp", "1.0.0-SNAPSHOT")
	want := filepath.Join("prj", "build", "libs", "myapp-1.0.0-SNAPSHOT.jar")
	if got != want {
		t.Errorf("expected %s, got %s", want, got)
	}
}

func TestSetAppDescriptorName(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			"replace existing name",
			"kind: \"Application\"\nname: \"com.example.old\"\ntitle: \"T\"\n",
			"kind: \"Application\"\nname: \"com.example.new\"\ntitle: \"T\"\n",
		},
		{
			"replace unquoted name with comment",
			"kind: \"Application\"\nname:   com.example.old   # app name\n",
			"kind: \"Application\"\nname: \"com.example.new\"\n",
		},
		{
			"insert after kind",
			"# descriptor\nkind: \"Application\"\ntitle: \"T\"\n",
			"# descriptor\nkind: \"Application\"\nname: \"com.example.new\"\ntitle: \"T\"\n",
		},
		{
			"insert at top without kind",
			"title: \"T\"\n",
			"name: \"com.example.new\"\ntitle: \"T\"\n",
		},
		{
			"insert after document start without kind",
			"---\ntitle: \"T\"\n",
			"---\nname: \"com.example.new\"\ntitle: \"T\"\n",
		},
		{
			"keeps CRLF",
			"kind: \"Application\"\r\ntitle: \"T\"\r\n",
			"kind: \"Application\"\r\nname: \"com.example.new\"\r\ntitle: \"T\"\r\n",
		},
		{
			"indented name is not top level",
			"kind: \"Application\"\nconfig:\n  name: \"x\"\n",
			"kind: \"Application\"\nname: \"com.example.new\"\nconfig:\n  name: \"x\"\n",
		},
		{
			"adds trailing newline",
			"kind: \"Application\"",
			"kind: \"Application\"\nname: \"com.example.new\"\n",
		},
		{
			"keeps BOM",
			"\xEF\xBB\xBFkind: \"Application\"\n",
			"\xEF\xBB\xBFkind: \"Application\"\nname: \"com.example.new\"\n",
		},
		{
			"empty file",
			"",
			"name: \"com.example.new\"\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "enonic.yaml")
			if err := os.WriteFile(file, []byte(tc.in), 0644); err != nil {
				t.Fatal(err)
			}
			if err := setAppDescriptorName(file, "com.example.new"); err != nil {
				t.Fatalf("setAppDescriptorName failed: %v", err)
			}
			got, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("expected %q, got %q", tc.want, string(got))
			}
		})
	}

	if err := setAppDescriptorName("", "com.example.new"); err == nil {
		t.Error("expected an error for a missing descriptor file")
	}
}

func TestSetAppDescriptorVersion(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			"insert after name",
			"kind: \"Application\"\nname: \"com.example.myapp\"\ntitle: \"T\"\n",
			"kind: \"Application\"\nname: \"com.example.myapp\"\nversion: \"1.0.0-SNAPSHOT\"\ntitle: \"T\"\n",
		},
		{
			"insert after kind without name",
			"kind: \"Application\"\ntitle: \"T\"\n",
			"kind: \"Application\"\nversion: \"1.0.0-SNAPSHOT\"\ntitle: \"T\"\n",
		},
		{
			"replace existing version",
			"kind: \"Application\"\nversion: 0.1.0 # old\nname: \"com.example.myapp\"\n",
			"kind: \"Application\"\nversion: \"1.0.0-SNAPSHOT\"\nname: \"com.example.myapp\"\n",
		},
		{
			"insert at top without kind and name",
			"title: \"T\"\n",
			"version: \"1.0.0-SNAPSHOT\"\ntitle: \"T\"\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "enonic.yaml")
			if err := os.WriteFile(file, []byte(tc.in), 0644); err != nil {
				t.Fatal(err)
			}
			if err := setAppDescriptorVersion(file, "1.0.0-SNAPSHOT"); err != nil {
				t.Fatalf("setAppDescriptorVersion failed: %v", err)
			}
			got, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("expected %q, got %q", tc.want, string(got))
			}
		})
	}
}
