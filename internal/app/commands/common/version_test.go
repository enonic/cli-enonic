package common

import (
	"strings"
	"testing"
)

func TestToSemanticVersion(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"1.0.0", "1.0.0"},
		{"1.0.0-SNAPSHOT", "1.0.0-SNAPSHOT"},
		{"1.0", "1.0.0"},
		{"2", "2.0.0"},
		{"v1.2.3", "1.2.3"},
		{"1.0.0-beta.1", "1.0.0-beta.1"},
		{"1.0.0-rc1+build.7", "1.0.0-rc1+build.7"},
		{"1.0.0+20261112", "1.0.0+20261112"},
		{" 1.2.3 ", "1.2.3"},
	}
	for _, tc := range cases {
		got, err := ToSemanticVersion(tc.in)
		if err != nil {
			t.Errorf("%q: unexpected error %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%q: expected %q, got %q", tc.in, tc.want, got)
		}
	}
	for _, in := range []string{"", "abc", "1.0.0.SNAPSHOT", "1.0.0.1"} {
		if _, err := ToSemanticVersion(in); err == nil {
			t.Errorf("%q: expected an error", in)
		}
	}
}

func TestValidateSemanticVersion(t *testing.T) {
	for _, v := range []string{"1.0.0", "0.0.0", "1.0.0-SNAPSHOT", "8.2.0-beta.1", "1.0.0-rc.1+build.7", "1.0.0+sha-abc", "10.20.30"} {
		if err := ValidateSemanticVersion("version", v); err != nil {
			t.Errorf("%q: unexpected error %v", v, err)
		}
	}
	for _, v := range []string{"", "1", "1.0", "1.0.0.SNAPSHOT", "1.0.0.1", "01.0.0", "v1.0.0", "1.x", "1.0.0-", "1.0.0-SNAP SHOT", "1.0.0-01"} {
		err := ValidateSemanticVersion("minSystemVersion", v)
		if err == nil {
			t.Errorf("%q: expected an error", v)
		} else if !strings.Contains(err.Error(), "minSystemVersion") {
			t.Errorf("%q: error must name the field, got %v", v, err)
		}
	}
}

func TestValidateAppDescriptorVersions(t *testing.T) {
	cases := []struct {
		name              string
		version, min, max string
		want              string
	}{
		{"version and min", "1.0.0", "8.2.0", "", ""},
		{"all declared", "1.0.0-SNAPSHOT", "8.2.0", "9.0.0", ""},
		{"missing version", "", "8.2.0", "", "application version is missing"},
		{"missing version and min", "", "", "", "application version is missing"},
		{"missing min", "1.0.0", "", "", "minSystemVersion is missing"},
		{"missing min with max", "1.0.0", "", "9.0.0", "minSystemVersion is missing"},
		{"osgi version", "1.0.0.SNAPSHOT", "8.2.0", "", "invalid version '1.0.0.SNAPSHOT'"},
		{"short version", "1.0", "8.2.0", "", "invalid version '1.0'"},
		{"invalid min", "1.0.0", "8.1", "", "invalid minSystemVersion"},
		{"min below first codeless XP", "1.0.0", "8.0.4", "", "lower than 8.2.0"},
		{"min at first codeless XP", "1.0.0", "8.2.0", "", ""},
		{"min snapshot of first codeless XP", "1.0.0", "8.2.0-SNAPSHOT", "", ""},
		{"min above first codeless XP", "1.0.0", "8.2.0", "", ""},
		{"invalid max", "1.0.0", "8.2.0", "nine", "invalid maxSystemVersion"},
		{"min equals max", "1.0.0", "8.2.0", "8.2.0", "must be lower than"},
		{"min above max", "1.0.0", "9.0.0", "8.2.0", "must be lower than"},
		{"pre-release ignored in range check", "1.0.0", "8.2.0-SNAPSHOT", "8.3.0", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAppDescriptorVersions(&AppDescriptor{Version: tc.version, MinSystemVersion: tc.min, MaxSystemVersion: tc.max})
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
