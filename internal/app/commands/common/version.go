package common

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Masterminds/semver"
)

// Semantic version (https://semver.org): MAJOR.MINOR.PATCH, an optional pre-release after a hyphen, an optional build
// metadata after a plus. XP parses the versions declared by the application descriptor (version, minSystemVersion,
// maxSystemVersion) with the same rule and converts them to bundle versions itself (1.0.0-SNAPSHOT becomes
// 1.0.0.SNAPSHOT), so the descriptor declares 1.0.0-SNAPSHOT, not the OSGi form 1.0.0.SNAPSHOT, and not 1.0.
var semverRegex = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)` +
	`(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?` +
	`(?:\+([0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$`)

// ValidateSemanticVersion checks that the value is a semantic version, the format XP expects in the application descriptor
func ValidateSemanticVersion(field, value string) error {
	if !semverRegex.MatchString(value) {
		return fmt.Errorf("invalid %s '%s': expected a semantic version major.minor.patch[-prerelease][+build], e.g. 1.0.0 or 1.0.0-SNAPSHOT", field, value)
	}
	return nil
}

// ToSemanticVersion writes a version the way the application descriptor declares it: a full semantic version with
// three numeric parts. A loose version given to the project wizard is completed (1.0 becomes 1.0.0, v1.0.0 becomes
// 1.0.0), a pre-release and build metadata are kept (1.0.0-SNAPSHOT, 1.0.0-rc.1+build.7).
func ToSemanticVersion(version string) (string, error) {
	ver, err := semver.NewVersion(strings.TrimSpace(version))
	if err != nil {
		return "", fmt.Errorf("invalid version '%s': %w", version, err)
	}
	result := fmt.Sprintf("%d.%d.%d", ver.Major(), ver.Minor(), ver.Patch())
	if ver.Prerelease() != "" {
		result += "-" + ver.Prerelease()
	}
	if ver.Metadata() != "" {
		result += "+" + ver.Metadata()
	}
	if err := ValidateSemanticVersion("version", result); err != nil {
		return "", err
	}
	return result, nil
}

// compareVersionCores compares the numeric parts of two valid semantic versions, ignoring pre-release and build metadata
func compareVersionCores(a, b string) int {
	ma := semverRegex.FindStringSubmatch(a)
	mb := semverRegex.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		na, _ := strconv.Atoi(ma[i])
		nb, _ := strconv.Atoi(mb[i])
		if na != nb {
			if na < nb {
				return -1
			}
			return 1
		}
	}
	return 0
}

// ValidateAppDescriptorVersions checks the versions declared by the application descriptor the way XP does when the
// application is installed: version and minSystemVersion are required, each declared version must be a semantic
// version and the system version range must not be empty. minSystemVersion cannot be lower than the first XP version
// supporting codeless applications: an older XP would not install the jar at all.
func ValidateAppDescriptorVersions(descriptor *AppDescriptor) error {
	if descriptor.Version == "" {
		return fmt.Errorf("application version is missing: add 'version: \"1.0.0\"' to %s", APP_DESCRIPTOR_FILES[0])
	}
	if err := ValidateSemanticVersion("version", descriptor.Version); err != nil {
		return err
	}
	if descriptor.MinSystemVersion == "" {
		return fmt.Errorf("minSystemVersion is missing: add 'minSystemVersion: \"%s\"' to %s", MIN_CODELESS_APP_SYSTEM_VERSION, APP_DESCRIPTOR_FILES[0])
	}
	if err := ValidateSemanticVersion("minSystemVersion", descriptor.MinSystemVersion); err != nil {
		return err
	}
	if compareVersionCores(descriptor.MinSystemVersion, MIN_CODELESS_APP_SYSTEM_VERSION) < 0 {
		return fmt.Errorf("minSystemVersion '%s' is lower than %s, the first XP version supporting codeless applications", descriptor.MinSystemVersion, MIN_CODELESS_APP_SYSTEM_VERSION)
	}
	if descriptor.MaxSystemVersion != "" {
		if err := ValidateSemanticVersion("maxSystemVersion", descriptor.MaxSystemVersion); err != nil {
			return err
		}
	}
	if descriptor.MaxSystemVersion != "" &&
		compareVersionCores(descriptor.MinSystemVersion, descriptor.MaxSystemVersion) >= 0 {
		return fmt.Errorf("minSystemVersion '%s' must be lower than maxSystemVersion '%s'", descriptor.MinSystemVersion, descriptor.MaxSystemVersion)
	}
	return nil
}
