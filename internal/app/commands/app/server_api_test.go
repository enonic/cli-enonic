package app

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli"
)

func isolateEnonicHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".enonic"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".enonic", ".enonic"), []byte("SessionID = \"test-session\"\n"), 0640); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENONIC_CLI_HOME_PATH", home)
}

func TestApplicationInfosNameApplicationsByTitle(t *testing.T) {
	raw := `{"applications":[{"key":"com.enonic.app.superhero","title":"Superhero","version":"2.0.5","state":"started","local":false,"system":false},{"key":"com.enonic.app.local","version":"1.0.0","state":"stopped","local":true,"system":false}]}`
	var infos ApplicationInfos
	if err := json.Unmarshal([]byte(raw), &infos); err != nil {
		t.Fatal(err)
	}
	apps := infos.result().Applications
	if len(apps) != 2 || apps[0].DisplayName != "Superhero" || apps[1].DisplayName != "" || !apps[1].Local {
		t.Fatalf("unexpected applications %+v", apps)
	}
	if installed := infos.Applications[0].installed(); installed.DisplayName != "Superhero" || installed.Version != "2.0.5" {
		t.Fatalf("unexpected installed application %+v", installed)
	}
}

func TestAppRequests_ServerApi(t *testing.T) {
	isolateEnonicHome(t)
	c := cli.NewContext(nil, flag.NewFlagSet("test", 0), nil)

	jar := filepath.Join(t.TempDir(), "app.jar")
	if err := os.WriteFile(jar, []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}
	for want, path := range map[string]string{
		"/server:app/install": createInstallRequest(c, jar, "", true, false).URL.Path,
		"/server:app/pull":    createInstallRequest(c, "", "https://repo.example/app.jar", true, false).URL.Path,
		"/server:app/start":   createStartRequest(c, "com.enonic.app.superhero", true).URL.Path,
		"/server:app/stop":    createStopRequest(c, "com.enonic.app.superhero", true).URL.Path,
		"/app/start":          createStartRequest(c, "com.enonic.app.superhero", false).URL.Path,
	} {
		if path != want {
			t.Errorf("got %s, want %s", path, want)
		}
	}
}

func installContext(t *testing.T, args ...string) *cli.Context {
	set := flag.NewFlagSet("test", 0)
	for _, f := range Install.Flags {
		f.Apply(set)
	}
	if err := set.Parse(args); err != nil {
		t.Fatal(err)
	}
	return cli.NewContext(nil, set, nil)
}

func TestInstallSendsTheChecksum(t *testing.T) {
	isolateEnonicHome(t)
	for _, server := range []bool{true, false} {
		for _, sha := range []string{strings.Repeat("Ab", 64), " " + strings.Repeat("Ab", 64) + " ", " \t ", ""} {
			c := installContext(t, "--url", "https://repo.example/app.jar", "--sha512", sha)
			if err := validateSha512(c); err != nil {
				t.Fatal(err)
			}
			var params map[string]string
			if err := json.NewDecoder(createInstallRequest(c, "", "https://repo.example/app.jar", server, false).Body).Decode(&params); err != nil {
				t.Fatal(err)
			}
			if got, ok := params["sha512"]; params["URL"] != "https://repo.example/app.jar" || !ok || got != sha {
				t.Fatalf("server=%v, sha512=%q: unexpected params %v", server, sha, params)
			}
		}
	}
}

func TestInstallWithoutChecksumSendsNone(t *testing.T) {
	isolateEnonicHome(t)
	c := installContext(t, "--url", "https://repo.example/app.jar")
	var params map[string]string
	if err := json.NewDecoder(createInstallRequest(c, "", "https://repo.example/app.jar", true, false).Body).Decode(&params); err != nil {
		t.Fatal(err)
	}
	if _, ok := params["sha512"]; ok {
		t.Fatalf("unexpected sha512 in %v", params)
	}
}

func TestInstallChecksumNeedsUrl(t *testing.T) {
	for _, sha := range []string{"abc", " \t ", ""} {
		for _, args := range [][]string{nil, {"--file", "app.jar"}, {"--url", " \t "}} {
			err := validateSha512(installContext(t, append(args, "--sha512", sha)...))
			if err == nil || !strings.Contains(err.Error(), "needs --url") {
				t.Fatalf("args=%v, sha512=%q: expected --sha512 without --url to be refused, got %v", args, sha, err)
			}
		}
	}
	// the server judges the value, so one that is no SHA-512 still goes out
	if err := validateSha512(installContext(t, "--url", "https://repo.example/app.jar", "--sha512", "abc")); err != nil {
		t.Fatal(err)
	}
}

func TestInstallChecksumRejectsFileWithUrl(t *testing.T) {
	for _, sha := range []string{"abc", " \t ", ""} {
		c := installContext(t, "--file", " app.jar ", "--url", "https://repo.example/app.jar", "--sha512", sha)
		err := Install.Action.(func(*cli.Context) error)(c)
		if err == nil || !strings.Contains(err.Error(), "cannot be used with --file") {
			t.Fatalf("sha512=%q: expected --sha512 with --file to be refused, got %v", sha, err)
		}
	}
}

func TestInstallWithoutChecksumPreservesFilePrecedence(t *testing.T) {
	jar := filepath.Join(t.TempDir(), "app.jar")
	if err := os.WriteFile(jar, []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}
	c := installContext(t, "--file", jar, "--url", "https://repo.example/app.jar")
	if err := validateSha512(c); err != nil {
		t.Fatal(err)
	}
	if file, url := ensureURLOrFileFlag(c); file != jar || url != "" {
		t.Fatalf("expected file precedence, got file=%q, url=%q", file, url)
	}
}
