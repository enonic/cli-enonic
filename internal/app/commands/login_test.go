package commands

import (
	"bufio"
	"bytes"
	"cli-enonic/internal/app/commands/common"
	"cli-enonic/internal/app/commands/remote"
	"cli-enonic/internal/app/util"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/urfave/cli"
)

// fakeAuthorizationServer redirects an authorization request to its redirect URI with a code, and gives a
// token for that code and the PKCE verifier
func fakeAuthorizationServer(t *testing.T) *httptest.Server {
	var challenge string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		switch r.URL.Path {
		case "/authorize":
			challenge = r.Form.Get("code_challenge")
			http.Redirect(w, r, r.Form.Get("redirect_uri")+"?"+url.Values{"code": {"c1"}, "state": {r.Form.Get("state")}}.Encode(), http.StatusFound)
		case "/token":
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			w.Header().Set("Content-Type", "application/json")
			if r.Form.Get("code") != "c1" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"access_token": "at", "expires_in": 60})
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// A browser on another device lands on an error page; the user pastes its address, after a wrong line.
func TestBrowserLoginCompletedByPaste(t *testing.T) {
	server := fakeAuthorizationServer(t)
	reader, writer := io.Pipe()
	defer writer.Close()
	browserAvailable = func() bool { return true }
	openBrowser = func(u string) error {
		go func() {
			noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			res, err := noFollow.Get(u)
			if err != nil {
				writer.CloseWithError(err)
				return
			}
			res.Body.Close()
			io.WriteString(writer, "not the address\n"+res.Header.Get("Location")+"\n")
		}()
		return nil
	}
	loginInput = reader
	interactive = func() bool { return true }
	t.Cleanup(func() {
		browserAvailable, openBrowser, loginInput, interactive = detectBrowser, openDefaultBrowser, os.Stdin, isTerminal
	})
	go io.WriteString(writer, "\n")

	token, err := browserLogin(http.DefaultClient, &common.OAuthEndpoints{Authorization: server.URL + "/authorize", Token: server.URL + "/token"})
	if err != nil || token.AccessToken != "at" {
		t.Fatalf("got %+v %v", token, err)
	}
}

func TestBrowserAvailable(t *testing.T) {
	for _, name := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY", "DISPLAY", "WAYLAND_DISPLAY"} {
		t.Setenv(name, "")
	}
	desktop := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	if got := detectBrowser(); got != desktop {
		t.Fatalf("no display: got %v", got)
	}
	t.Setenv("DISPLAY", ":0")
	if !detectBrowser() {
		t.Fatal("with a display: no browser")
	}
	t.Setenv("SSH_CONNECTION", "10.0.0.1 22 10.0.0.2 22")
	if detectBrowser() {
		t.Fatal("over SSH: a browser")
	}
}

// An opener that runs the browser in the foreground must not hold up the login: the callback is taken and the
// code exchanged while the browser is still running.
func TestBrowserLoginWhileTheBrowserRuns(t *testing.T) {
	server := fakeAuthorizationServer(t)
	stop := make(chan struct{})
	defer close(stop)
	browserAvailable = func() bool { return true }
	browserStartWait = 10 * time.Millisecond
	openBrowser = func(u string) error {
		go http.Get(u) // the browser goes through authorization and back to the CLI
		<-stop         // and keeps running
		return nil
	}
	loginInput = strings.NewReader("\n")
	interactive = func() bool { return true }
	t.Cleanup(func() {
		browserAvailable, openBrowser, loginInput, interactive, browserStartWait = detectBrowser, openDefaultBrowser, os.Stdin, isTerminal, time.Second
	})

	done := make(chan error, 1)
	go func() {
		token, err := browserLogin(http.DefaultClient, &common.OAuthEndpoints{Authorization: server.URL + "/authorize", Token: server.URL + "/token"})
		if err == nil && token.AccessToken != "at" {
			err = io.ErrUnexpectedEOF
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("login waited for the browser to exit")
	}
}

func TestStartBrowser(t *testing.T) {
	browserStartWait = 50 * time.Millisecond
	t.Cleanup(func() { openBrowser, browserStartWait = openDefaultBrowser, time.Second })

	openBrowser = func(string) error { return io.EOF }
	if startBrowser("http://x") {
		t.Fatal("an opener that fails at once counts as opened")
	}
	block := make(chan struct{})
	defer close(block)
	openBrowser = func(string) error { <-block; return nil }
	start := time.Now()
	if !startBrowser("http://x") || time.Since(start) > time.Second {
		t.Fatal("waited for a running browser")
	}
}

func TestLoginTargetArguments(t *testing.T) {
	t.Setenv("ENONIC_CLI_HOME_PATH", t.TempDir())
	app := cli.NewApp()
	app.Commands = []cli.Command{Login}
	app.Writer = io.Discard
	app.ErrWriter = io.Discard
	app.ExitErrHandler = func(*cli.Context, error) {}

	err := app.Run([]string{"enonic", "login", "--env", "prod", "stage"})
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("argument with --env: %v", err)
	}
	if err := app.Run([]string{"enonic", "login", "prod", "stage"}); err == nil {
		t.Fatal("expected an error for two arguments")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("ENONIC_CLI_HOME_PATH"), ".enonic", "environments.toml")); !os.IsNotExist(err) {
		t.Fatalf("environments were written: %v", err)
	}
}

// fakeDeviceServer gives a device code and answers the token request once approved() is true
func fakeDeviceServer(t *testing.T, approved func() bool) *common.OAuthEndpoints {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/device/code":
			json.NewEncoder(w).Encode(map[string]interface{}{"device_code": "dc", "user_code": "BCDF-GHJK",
				"verification_uri": "https://idp.example/device", "verification_uri_complete": "https://idp.example/device?user_code=BCDF-GHJK",
				"expires_in": 60, "interval": 1})
		case "/token":
			if !approved() {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})
				return
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"access_token": "at", "expires_in": 60})
		}
	}))
	t.Cleanup(server.Close)
	return &common.OAuthEndpoints{DeviceAuthorization: server.URL + "/device/code", Token: server.URL + "/token"}
}

// openedUrls records what the browser was asked to open
type openedUrls struct {
	mu   sync.Mutex
	urls []string
}

func (o *openedUrls) open(u string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.urls = append(o.urls, u)
	return nil
}

func (o *openedUrls) list() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.urls...)
}

func promptSetup(t *testing.T, input io.Reader, browser, terminal bool) *openedUrls {
	opened := &openedUrls{}
	browserAvailable = func() bool { return browser }
	interactive = func() bool { return terminal }
	openBrowser = opened.open
	loginInput = input
	t.Cleanup(func() {
		browserAvailable, openBrowser, loginInput, interactive = detectBrowser, openDefaultBrowser, os.Stdin, isTerminal
	})
	return opened
}

// Enter opens the browser at the complete verification URL, once, and the approval there ends the login.
func TestDeviceLoginEnterOpensBrowserOnce(t *testing.T) {
	opened := promptSetup(t, strings.NewReader("\n\n"), true, true)
	endpoints := fakeDeviceServer(t, func() bool { return len(opened.list()) > 0 })

	token, err := deviceLogin(http.DefaultClient, endpoints)
	if err != nil || token.AccessToken != "at" {
		t.Fatalf("got %+v %v", token, err)
	}
	if got := opened.list(); len(got) != 1 || got[0] != "https://idp.example/device?user_code=BCDF-GHJK" {
		t.Fatalf("opened %v", got)
	}
}

// Approval on another device ends the login without anyone pressing Enter.
func TestDeviceLoginApprovedBeforeEnter(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	opened := promptSetup(t, reader, true, true)
	endpoints := fakeDeviceServer(t, func() bool { return true })

	token, err := deviceLogin(http.DefaultClient, endpoints)
	if err != nil || token.AccessToken != "at" {
		t.Fatalf("got %+v %v", token, err)
	}
	if got := opened.list(); len(got) != 0 {
		t.Fatalf("opened %v", got)
	}
}

// Without a browser here, or without a terminal, nothing is opened, whatever is read.
func TestDeviceLoginWithoutPrompt(t *testing.T) {
	for _, c := range []struct{ browser, terminal bool }{{false, true}, {true, false}} {
		opened := promptSetup(t, strings.NewReader("\n"), c.browser, c.terminal)
		endpoints := fakeDeviceServer(t, func() bool { return true })

		token, err := deviceLogin(http.DefaultClient, endpoints)
		if err != nil || token.AccessToken != "at" {
			t.Fatalf("%+v: got %+v %v", c, token, err)
		}
		if got := opened.list(); len(got) != 0 {
			t.Fatalf("%+v: opened %v", c, got)
		}
	}
}

// Without a terminal an empty line opens nothing, and a pasted address still logs in.
func TestBrowserLoginWithoutTerminalPasteOnly(t *testing.T) {
	server := fakeAuthorizationServer(t)
	reader, writer := io.Pipe()
	defer writer.Close()
	opened := promptSetup(t, reader, true, false)
	urls := printedUrls(t)

	done := make(chan error, 1)
	go func() {
		token, err := browserLogin(http.DefaultClient, &common.OAuthEndpoints{Authorization: server.URL + "/authorize", Token: server.URL + "/token"})
		if err == nil && token.AccessToken != "at" {
			err = io.ErrUnexpectedEOF
		}
		done <- err
	}()

	io.WriteString(writer, "\n")
	var authorizationUrl string
	select {
	case authorizationUrl = <-urls:
	case <-time.After(5 * time.Second):
		t.Fatal("no URL printed")
	}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := noFollow.Get(authorizationUrl)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	io.WriteString(writer, res.Header.Get("Location")+"\n")

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("login did not finish")
	}
	if got := opened.list(); len(got) != 0 {
		t.Fatalf("opened %v", got)
	}
}

// printedUrls sends each indented URL written to stderr, the way the login shows the address to open
func printedUrls(t *testing.T) <-chan string {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = writer
	t.Cleanup(func() {
		os.Stderr = stderr
		writer.Close()
	})
	urls := make(chan string, 4)
	go func() {
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "http") {
				urls <- line
			}
		}
	}()
	return urls
}

// fakeXp serves OAuth discovery from the challenge of a request without a token, device login that is approved at once, and revocation, all at one origin. Each
// login gets the next refresh token: rt1, rt2, ...
type fakeXp struct {
	server           *httptest.Server
	mu               sync.Mutex
	logins           int
	askedScopes      []string
	revoked          []url.Values
	revocationStatus int
	noRevocation     bool
	// the algorithms DPoP proofs are taken in, none for a server without DPoP
	dpopAlgs []string
	// the DPoP header of each token request
	proofs []string
}

func newFakeXp(t *testing.T) *fakeXp {
	xp := &fakeXp{revocationStatus: 200}
	xp.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xp.mu.Lock()
		defer xp.mu.Unlock()
		base := xp.server.URL
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			// as XP answers a request without a token: the challenge names the protected resource metadata
			w.Header().Add("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource":
			json.NewEncoder(w).Encode(map[string]interface{}{"resource": base, "authorization_servers": []string{base}})
		case "/.well-known/oauth-authorization-server":
			metadata := map[string]interface{}{"issuer": base, "device_authorization_endpoint": base + "/device/code",
				"token_endpoint": base + "/token"}
			if !xp.noRevocation {
				metadata["revocation_endpoint"] = base + "/revoke"
			}
			if xp.dpopAlgs != nil {
				metadata["dpop_signing_alg_values_supported"] = xp.dpopAlgs
			}
			json.NewEncoder(w).Encode(metadata)
		case "/device/code":
			r.ParseForm()
			xp.askedScopes = append(xp.askedScopes, r.PostForm.Get("scope"))
			json.NewEncoder(w).Encode(map[string]interface{}{"device_code": "dc", "user_code": "BCDF-GHJK",
				"verification_uri": base + "/device", "expires_in": 60, "interval": 1})
		case "/token":
			xp.logins++
			xp.proofs = append(xp.proofs, r.Header.Get("DPoP"))
			// a login asked for with a proof is bound to its key
			tokenType := "Bearer"
			if r.Header.Get("DPoP") != "" && xp.dpopAlgs != nil {
				tokenType = "DPoP"
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"access_token": fmt.Sprintf("at%d", xp.logins),
				"token_type": tokenType, "refresh_token": fmt.Sprintf("rt%d", xp.logins), "expires_in": 3600})
		case "/revoke":
			r.ParseForm()
			if r.URL.RawQuery != "" {
				t.Errorf("revocation with a query: %s", r.URL.RawQuery)
			}
			xp.revoked = append(xp.revoked, r.PostForm)
			w.WriteHeader(xp.revocationStatus)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(xp.server.Close)
	return xp
}

// loginApp runs the login and logout commands against the fake XP as a one-off url, with an empty enonic dir
func loginApp(t *testing.T, xp *fakeXp) func(args ...string) error {
	t.Setenv("ENONIC_CLI_HOME_PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv(util.BETA_ENV_VAR, "true")
	t.Setenv(remote.CLI_ENV, "")
	t.Setenv(remote.CLI_REMOTE_URL, xp.server.URL)
	promptSetup(t, strings.NewReader(""), false, false)
	app := cli.NewApp()
	app.Commands = []cli.Command{Login, Logout}
	app.Writer = io.Discard
	app.ErrWriter = io.Discard
	app.ExitErrHandler = func(*cli.Context, error) {}
	return func(args ...string) error {
		return app.Run(append([]string{"enonic"}, args...))
	}
}

func TestLoginAgainEndsTheLoginItReplaces(t *testing.T) {
	xp := newFakeXp(t)
	run := loginApp(t, xp)

	if err := run("login", "--scope", "read:content"); err != nil {
		t.Fatal(err)
	}
	if len(xp.revoked) != 0 {
		t.Fatalf("a first login replaces nothing, revoked %v", xp.revoked)
	}
	if err := run("login", "--add-scope", "repo,read:content"); err != nil {
		t.Fatal(err)
	}
	if got := xp.askedScopes; len(got) != 2 || got[0] != "read:content" || got[1] != "read:content repo" {
		t.Fatalf("asked for scopes %q", got)
	}
	if len(xp.revoked) != 1 || xp.revoked[0].Get("token") != "rt1" || xp.revoked[0].Get("client_id") != common.CLI_CLIENT_ID {
		t.Fatalf("revoked %v", xp.revoked)
	}
	stored := common.StoredAccessToken(remote.GetActiveRemote())
	if stored == nil || stored.RefreshToken != "rt2" || stored.Scope != "read:content repo" {
		t.Fatalf("stored login %+v", stored)
	}

	if err := run("logout"); err != nil {
		t.Fatal(err)
	}
	if len(xp.revoked) != 2 || xp.revoked[1].Get("token") != "rt2" {
		t.Fatalf("logout revoked %v", xp.revoked)
	}
	if common.StoredAccessToken(remote.GetActiveRemote()) != nil {
		t.Fatal("the login is still stored")
	}
}

func TestLoginAgainSucceedsWhenTheOldLoginCannotBeEnded(t *testing.T) {
	xp := newFakeXp(t)
	xp.revocationStatus = 503
	run := loginApp(t, xp)
	for i := 0; i < 2; i++ {
		if err := run("login"); err != nil {
			t.Fatal(err)
		}
	}
	if len(xp.revoked) != 1 {
		t.Fatalf("revocation requests %v", xp.revoked)
	}
	if stored := common.StoredAccessToken(remote.GetActiveRemote()); stored == nil || stored.RefreshToken != "rt2" {
		t.Fatalf("stored login %+v", stored)
	}

	unadvertised := newFakeXp(t)
	unadvertised.noRevocation = true
	run = loginApp(t, unadvertised)
	for i := 0; i < 2; i++ {
		if err := run("login"); err != nil {
			t.Fatal(err)
		}
	}
	if len(unadvertised.revoked) != 0 {
		t.Fatalf("revocation requests %v", unadvertised.revoked)
	}
	if stored := common.StoredAccessToken(remote.GetActiveRemote()); stored == nil || stored.RefreshToken != "rt2" {
		t.Fatalf("stored login %+v", stored)
	}
	if err := run("logout"); err != nil {
		t.Fatal(err)
	}
}

func TestAddScopeNeedsALoginAndExcludesScope(t *testing.T) {
	xp := newFakeXp(t)
	run := loginApp(t, xp)

	err := run("login", "--scope", "read:content", "--add-scope", "repo")
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("--scope with --add-scope: %v", err)
	}
	err = run("login", "--add-scope", "repo")
	if err == nil || !strings.Contains(err.Error(), "--scope") {
		t.Fatalf("--add-scope without a login: %v", err)
	}
	if xp.logins != 0 || len(xp.askedScopes) != 0 {
		t.Fatalf("a refused command reached the server: %d logins, asked %q", xp.logins, xp.askedScopes)
	}
}

func TestEndLoginWarnsWhenTheServerDoesNotTakeIt(t *testing.T) {
	status := http.StatusServiceUnavailable
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	defer server.Close()
	login := &common.AccessToken{RefreshToken: "rt1", TokenEndpoint: server.URL + "/token", RevocationEndpoint: server.URL + "/revoke"}

	var out bytes.Buffer
	endLogin(http.DefaultClient, login, nil, &out)
	if !strings.Contains(out.String(), "could not be ended at the server") {
		t.Fatalf("a login the server keeps is warned about, got %q", out.String())
	}

	out.Reset()
	endLogin(http.DefaultClient, &common.AccessToken{RefreshToken: "rt1", TokenEndpoint: server.URL + "/token"}, nil, &out)
	if !strings.Contains(out.String(), "could not be ended at the server") {
		t.Fatalf("a login whose server names no revocation endpoint is warned about, got %q", out.String())
	}

	out.Reset()
	status = http.StatusOK
	endLogin(http.DefaultClient, login, nil, &out)
	endLogin(http.DefaultClient, &common.AccessToken{TokenEndpoint: server.URL + "/token"}, nil, &out)
	endLogin(http.DefaultClient, nil, nil, &out)
	if out.Len() != 0 {
		t.Fatalf("an ended login and one with nothing to end are quiet, got %q", out.String())
	}
}

func TestLogoutTakesTheClientCertificateLoginDoes(t *testing.T) {
	names := map[string]bool{}
	for _, flag := range Logout.Flags {
		names[flag.GetName()] = true
	}
	for _, flag := range []cli.Flag{common.CLIENT_KEY_FLAG, common.CLIENT_CERT_FLAG} {
		if !names[flag.GetName()] {
			t.Errorf("logout ends the login at the server, so it takes --%s like login", flag.GetName())
		}
	}
}
