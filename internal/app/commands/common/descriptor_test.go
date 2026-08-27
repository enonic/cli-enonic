package common

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestIsCodelessProject(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"enonic.yaml", map[string]string{"enonic.yaml": "kind: \"Application\"\n"}, true},
		{"enonic.yml", map[string]string{"enonic.yml": "kind: \"Application\"\n"}, true},
		{"gradle wrapper wins", map[string]string{"enonic.yaml": "kind: \"Application\"\n", "gradlew": ""}, false},
		{"gradle bat wrapper wins", map[string]string{"enonic.yaml": "kind: \"Application\"\n", "gradlew.bat": ""}, false},
		{"empty folder", map[string]string{}, false},
		{"gradle only", map[string]string{"gradlew": ""}, false},
		{"legacy layout", map[string]string{"enonic/enonic.yaml": "kind: \"Application\"\n"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, tc.files)
			if got := IsCodelessProject(dir); got != tc.want {
				t.Errorf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestFindCmsDescriptorFile(t *testing.T) {
	dir := writeFiles(t, map[string]string{"cms/cms.yml": "kind: \"CMS\"\n"})
	if got := FindCmsDescriptorFile(dir); got != filepath.Join(dir, "cms", "cms.yml") {
		t.Errorf("unexpected cms descriptor path %q", got)
	}
	if got := FindCmsDescriptorFile(writeFiles(t, map[string]string{"cms.yaml": ""})); got != "" {
		t.Errorf("root cms.yaml must not be recognized, got %q", got)
	}
}

func TestReadAppDescriptor(t *testing.T) {
	dir := writeFiles(t, map[string]string{"enonic.yaml": `kind: "Application"
name: "com.example.myapp"
title: "My App"
description:
  text: "Desc"
  i18n: "app.description"
vendorName: "Enonic AS"
version: "1.0.0-SNAPSHOT"
minSystemVersion: "8.2.0"
maxSystemVersion: "9.0.0"
config:
  key: "value"
`})
	descriptor, err := ReadAppDescriptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if descriptor.Name != "com.example.myapp" || descriptor.Title.Text != "My App" ||
		descriptor.Description.Text != "Desc" || descriptor.Description.I18n != "app.description" ||
		descriptor.VendorName != "Enonic AS" || descriptor.Config == nil ||
		descriptor.Version != "1.0.0-SNAPSHOT" || descriptor.MinSystemVersion != "8.2.0" || descriptor.MaxSystemVersion != "9.0.0" {
		t.Errorf("unexpected descriptor %+v", descriptor)
	}

	if descriptor, err := ReadAppDescriptor(t.TempDir()); descriptor != nil || err != nil {
		t.Errorf("expected nil descriptor without error, got %+v, %v", descriptor, err)
	}

	unknown := writeFiles(t, map[string]string{"enonic.yaml": "kind: \"Application\"\ntype: \"Static\"\n"})
	if _, err := ReadAppDescriptor(unknown); err == nil || !strings.Contains(err.Error(), "type") {
		t.Errorf("expected an error naming the unknown field, got %v", err)
	}

	invalid := writeFiles(t, map[string]string{"enonic.yaml": "kind: [\n"})
	if _, err := ReadAppDescriptor(invalid); err == nil {
		t.Error("expected a parse error")
	}
}

func TestValidateAppName(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"com.example.myapp", ""},
		{"myapp", ""},
		{"my_app.v2", ""},
		{"MyApp", ""},
		{strings.Repeat("a", 63), ""},
		{"", "missing"},
		{strings.Repeat("a", 64), "too long"},
		{"com-example", "not valid"},
		{".com", "not valid"},
		{"com.", "not valid"},
		{"com..x", "not valid"},
		{"a b", "not valid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAppName(tc.name)
			if tc.want == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestReadProjectName_FallsBackToDescriptor(t *testing.T) {
	dir := writeFiles(t, map[string]string{"enonic.yaml": "kind: \"Application\"\nname: \"com.example.myapp\"\n"})
	if got := ReadProjectName(dir); got != "com.example.myapp" {
		t.Errorf("expected name from descriptor, got %q", got)
	}
	if got := ReadProjectName(writeFiles(t, map[string]string{})); got != "" {
		t.Errorf("expected empty name, got %q", got)
	}
}

func TestReadProjectDistroVersion_CodelessProject(t *testing.T) {
	cases := map[string]struct{ descriptor, want string }{
		"declared":               {"kind: \"Application\"\nminSystemVersion: \"8.2.0\"\n", "8.2.0"},
		"declared snapshot":      {"kind: \"Application\"\nminSystemVersion: \"8.2.0-SNAPSHOT\"\n", "8.2.0-SNAPSHOT"},
		"not declared":           {"kind: \"Application\"\n", MIN_CODELESS_APP_SYSTEM_VERSION},
		"invalid":                {"kind: \"Application\"\nminSystemVersion: \"8.x\"\n", MIN_CODELESS_APP_SYSTEM_VERSION},
		"below codeless support": {"kind: \"Application\"\nminSystemVersion: \"7.7.0\"\n", MIN_CODELESS_APP_SYSTEM_VERSION},
		"unreadable":             {"kind: [\n", MIN_CODELESS_APP_SYSTEM_VERSION},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"enonic.yaml": tc.descriptor})
			if got := ReadProjectDistroVersion(dir); got != tc.want {
				t.Errorf("expected %s, got %s", tc.want, got)
			}
		})
	}
}

func TestIsSchemaResourcePath(t *testing.T) {
	cases := map[string]bool{
		// application descriptor and icon, current and legacy names
		"enonic.yaml":      true,
		"enonic.yml":       true,
		"enonic.svg":       true,
		"application.yaml": true,
		"application.yml":  true,
		"application.svg":  true,
		"enonic.png":       false,
		"other.yaml":       false,
		// cms and style descriptors
		"cms/cms.yaml":         true,
		"cms/cms.yml":          true,
		"cms/style/style.yaml": true,
		"cms/style/style.yml":  true,
		"cms/style.yaml":       false,
		"cms/README.yaml":      false,
		"cms/notes.yml":        false,
		// schema descriptors, flat and legacy folder structure
		"cms/content-types/article.yaml":         true,
		"cms/content-types/article/article.yaml": true,
		"cms/content-types/article/article.yml":  true,
		"cms/form-fragments/address.yaml":        true,
		"cms/mixins/seo.yaml":                    true,
		"cms/parts/hero.yaml":                    true,
		"cms/layouts/two-column/two-column.yaml": true,
		"cms/pages/default.yaml":                 true,
		"cms/macros/youtube.yaml":                true,
		"cms/content-types/article/other.yaml":   false, // the file is not named after its folder
		"cms/content-types/a/b/c.yaml":           false, // too deep
		"cms/x-data/extra.yaml":                  false, // unknown kind
		"cms/content-types/article.yaml.bak":     false,
		"cms/content-types/article/article.json": false,
		"cms/content-types/.yaml":                false,
		"cms/content-types/article/article.YAML": false, // XP matches case-sensitively
		// schema icons
		"cms/content-types/article.svg":         true,
		"cms/content-types/article/article.png": true,
		"cms/form-fragments/address.png":        true,
		"cms/mixins/seo.svg":                    true,
		"cms/parts/hero.png":                    true,
		"cms/macros/youtube.svg":                true,
		"cms/layouts/two-column.svg":            false, // layouts and pages have no icons
		"cms/pages/default/default.svg":         false,
		"cms/content-types/article/icon.png":    false,
		"cms/content-types/article/article.jpg": false,
		// phrases
		"cms/i18n/phrases/phrases.properties":     true,
		"cms/i18n/phrases/phrases_en.properties":  true,
		"cms/i18n/phrases.properties":             false,
		"cms/i18n/phrases/sub/phrases.properties": false,
		"cms/i18n/phrases/phrases.yaml":           false,
		// nothing else
		"cms/.gitkeep":                    false,
		"cms/site.json":                   false,
		"README.md":                       false,
		"META-INF/MANIFEST.MF":            false,
		"src/main/resources/cms/cms.yaml": false,
	}
	for path, want := range cases {
		if got := IsSchemaResourcePath(path); got != want {
			t.Errorf("IsSchemaResourcePath(%q) = %v, want %v", path, got, want)
		}
	}
}
