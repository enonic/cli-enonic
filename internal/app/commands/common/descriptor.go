package common

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// MIN_CODELESS_APP_SYSTEM_VERSION is the first XP version supporting codeless applications: the minSystemVersion of a codeless
// application cannot be lower, and it is the XP version assumed for the project until the descriptor declares one
const MIN_CODELESS_APP_SYSTEM_VERSION = "8.2.0"

// APP_ICON_FILE is the application icon, read by XP from the jar root
const APP_ICON_FILE = "enonic.svg"

// CMS_DIR_NAME is the folder holding the schema resources; XP treats an application shipping cms/cms.yaml as the owner of its schema
const CMS_DIR_NAME = "cms"

const MAX_APP_NAME_LENGTH = 63

// APP_DESCRIPTOR_FILES lists the application descriptor file names in order of preference, all at the project root
var APP_DESCRIPTOR_FILES = []string{"enonic.yaml", "enonic.yml"}

var CMS_DESCRIPTOR_FILES = []string{"cms.yaml", "cms.yml"}

var GRADLE_WRAPPER_FILES = []string{"gradlew", "gradlew.bat"}

// AppNameRegex is the XP rule for application names (ApplicationKey)
var AppNameRegex = regexp.MustCompile(`^\w+(?:\.\w+)*$`)

type LocalizedText struct {
	Text string `yaml:"text"`
	I18n string `yaml:"i18n"`
}

func (t *LocalizedText) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		t.Text = node.Value
		t.I18n = ""
		return nil
	case yaml.MappingNode:
		type plain LocalizedText
		var value plain
		if err := node.Decode(&value); err != nil {
			return err
		}
		*t = LocalizedText(value)
		return nil
	default:
		return fmt.Errorf("line %d: localized text must be a string or an object", node.Line)
	}
}

// AppDescriptor mirrors the fields accepted by XP in enonic.yaml. Unknown fields are rejected, like XP does.
type AppDescriptor struct {
	Kind        string        `yaml:"kind"`
	Name        string        `yaml:"name"`
	Title       LocalizedText `yaml:"title"`
	Description LocalizedText `yaml:"description"`
	VendorName  string        `yaml:"vendorName"`
	VendorUrl   string        `yaml:"vendorUrl"`
	Url         string        `yaml:"url"`
	Config      any           `yaml:"config"`
	// versions are kept as written; XP reads them as semantic versions, see ValidateAppDescriptorVersions
	Version          string `yaml:"version"`
	MinSystemVersion string `yaml:"minSystemVersion"`
	MaxSystemVersion string `yaml:"maxSystemVersion"`
}

func findRegularFile(dir string, names []string) string {
	for _, name := range names {
		file := filepath.Join(dir, name)
		if stat, err := os.Stat(file); err == nil && stat.Mode().IsRegular() {
			return file
		}
	}
	return ""
}

// FindAppDescriptorFile returns the path of enonic.yaml (or enonic.yml) in the project root, or "" when absent
func FindAppDescriptorFile(prjPath string) string {
	return findRegularFile(prjPath, APP_DESCRIPTOR_FILES)
}

// FindCmsDescriptorFile returns the path of cms/cms.yaml (or cms/cms.yml) in the project, or "" when absent
func FindCmsDescriptorFile(prjPath string) string {
	return findRegularFile(filepath.Join(prjPath, CMS_DIR_NAME), CMS_DESCRIPTOR_FILES)
}

// HasGradleWrapper reports whether the project contains a gradle wrapper script for any OS
func HasGradleWrapper(prjPath string) bool {
	return findRegularFile(prjPath, GRADLE_WRAPPER_FILES) != ""
}

// IsCodelessProject reports whether the folder is a codeless application: an application descriptor at the project root
// and no gradle build. Codeless applications are packaged and installed by CLI itself.
func IsCodelessProject(prjPath string) bool {
	return FindAppDescriptorFile(prjPath) != "" && !HasGradleWrapper(prjPath)
}

// ReadAppDescriptor parses the application descriptor of the project. Returns nil without error when there is none.
func ReadAppDescriptor(prjPath string) (*AppDescriptor, error) {
	file := FindAppDescriptorFile(prjPath)
	if file == "" {
		return nil, nil
	}

	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("could not read '%s': %w", file, err)
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	var descriptor AppDescriptor
	if err := decoder.Decode(&descriptor); err != nil {
		return nil, fmt.Errorf("could not parse '%s': %w", file, err)
	}
	return &descriptor, nil
}

// ValidateAppName checks the application name against the XP rule for application keys
func ValidateAppName(name string) error {
	if name == "" {
		return fmt.Errorf("application name is missing: add 'name: \"com.example.myapp\"' to %s", APP_DESCRIPTOR_FILES[0])
	}
	if len(name) > MAX_APP_NAME_LENGTH {
		return fmt.Errorf("application name '%s' is too long (%d characters, max %d)", name, len(name), MAX_APP_NAME_LENGTH)
	}
	if !AppNameRegex.MatchString(name) {
		return fmt.Errorf("application name '%s' is not valid: it must consist of [a-zA-Z0-9_] segments separated by periods, e.g. com.example.myapp", name)
	}
	return nil
}

// schema resources XP serves from the application repository, mirroring SchemaResourcePaths in XP
var (
	// descriptors live below cms/<kind>/, flat (<name>.yaml) or in the legacy folder structure (<name>/<name>.yaml)
	schemaDescriptorKinds = map[string]bool{"content-types": true, "form-fragments": true, "mixins": true, "parts": true,
		"layouts": true, "pages": true, "macros": true}
	// icons exist for content types, form fragments, mixins, parts and macros only
	schemaIconKinds = map[string]bool{"content-types": true, "form-fragments": true, "mixins": true, "parts": true, "macros": true}

	descriptorExtensions = map[string]bool{"yaml": true, "yml": true}
	iconExtensions       = map[string]bool{"svg": true, "png": true}

	// application descriptor and icon at the root: enonic.yaml|yml, enonic.svg and the legacy application.*
	appRootResourceRegex = regexp.MustCompile(`^(?:enonic|application)\.(?:yaml|yml|svg)$`)
	// the cms descriptor (cms/cms.yaml) and the style descriptor (cms/style/style.yaml)
	cmsDescriptorRegex = regexp.MustCompile(`^cms/(?:cms|style/style)\.(?:yaml|yml)$`)
	phrasesRegex       = regexp.MustCompile(`^cms/i18n/phrases/[^/]+\.properties$`)
)

// IsSchemaResourcePath reports whether a path (forward slashes, relative to the project root) is a schema resource
// XP serves from the application repository: the application descriptor and icon, the cms and style descriptors,
// the descriptors and icons below cms/<kind>/ (flat, cms/parts/hero.yaml, or in the legacy folder structure,
// cms/parts/hero/hero.yaml) and the i18n phrases. These are the only files a codeless application may ship: XP rejects
// a jar without a manifest that contains anything else. Mirrors SchemaResourcePaths.SCHEMA_RESOURCE_PATTERN in XP.
func IsSchemaResourcePath(path string) bool {
	if appRootResourceRegex.MatchString(path) || cmsDescriptorRegex.MatchString(path) || phrasesRegex.MatchString(path) {
		return true
	}
	segments := strings.Split(path, "/")
	if len(segments) < 3 || len(segments) > 4 || segments[0] != CMS_DIR_NAME {
		return false
	}
	kind := segments[1]
	file := segments[len(segments)-1]
	dot := strings.LastIndex(file, ".")
	if dot <= 0 {
		return false
	}
	name, ext := file[:dot], file[dot+1:]
	// legacy folder structure: the file is named after its folder
	if len(segments) == 4 && segments[2] != name {
		return false
	}
	return descriptorExtensions[ext] && schemaDescriptorKinds[kind] || iconExtensions[ext] && schemaIconKinds[kind]
}
