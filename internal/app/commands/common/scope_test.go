package common

import (
	"cli-enonic/internal/app/commands/remote"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeScope(t *testing.T) {
	for given, want := range map[string]string{
		"":                               "",
		"iam.read":                       "iam.read",
		"cms.read app.read":              "cms.read app.read",
		"cms.read,app.read":              "cms.read app.read",
		" cms.read , app.read  app.read": "cms.read app.read",
	} {
		if got := NormalizeScope(given); got != want {
			t.Errorf("NormalizeScope(%q) = %q, want %q", given, got, want)
		}
	}
	if got := NormalizeScope("cms.read", "app.read cms.read"); got != "cms.read app.read" {
		t.Errorf("unexpected union %q", got)
	}
}

func TestRequestedScopeDefaultsToEverything(t *testing.T) {
	if got := (&OAuthEndpoints{}).RequestedScope(); got != CLI_SCOPE {
		t.Errorf("unexpected default scope %q", got)
	}
	if got := (&OAuthEndpoints{Scope: "iam.read"}).RequestedScope(); got != "iam.read" {
		t.Errorf("unexpected scope %q", got)
	}
}

func TestDeviceLoginAsksForTheScopeAndKeepsWhatWasGranted(t *testing.T) {
	asked := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		switch r.URL.Path {
		case "/device/code":
			asked = r.Form.Get("scope")
			jsonResponse(w, 200, map[string]interface{}{"device_code": "dc", "user_code": "BCDF-GHJK", "expires_in": 60, "interval": 0})
		case "/token":
			switch r.Form.Get("grant_type") {
			case DEVICE_CODE_GRANT_TYPE:
				jsonResponse(w, 200, map[string]interface{}{"access_token": "at1", "refresh_token": "rt1", "expires_in": 3600,
					"scope": "cms.read"})
			default:
				jsonResponse(w, 200, map[string]interface{}{"access_token": "at2", "expires_in": 3600})
			}
		}
	}))
	defer server.Close()
	endpoints := &OAuthEndpoints{DeviceAuthorization: server.URL + "/device/code", Token: server.URL + "/token",
		Scope: "cms.read app.read"}

	code, err := StartDeviceLogin(http.DefaultClient, endpoints)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "cms.read app.read" {
		t.Fatalf("asked for scope %q", asked)
	}
	token, err := PollDeviceLogin(http.DefaultClient, endpoints, code)
	if err != nil {
		t.Fatal(err)
	}
	if token.Scope != "cms.read" {
		t.Fatalf("the user kept one scope, the login has %q", token.Scope)
	}

	refreshed, err := refreshAccessToken(http.DefaultClient, token)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Scope != "cms.read" {
		t.Fatalf("a refresh that names no scope keeps the login's, got %q", refreshed.Scope)
	}
}

func TestMissingScope(t *testing.T) {
	response := func(status int, challenges ...string) *http.Response {
		header := http.Header{}
		for _, challenge := range challenges {
			header.Add("WWW-Authenticate", challenge)
		}
		return &http.Response{StatusCode: status, Header: header}
	}
	for name, test := range map[string]struct {
		res  *http.Response
		want string
	}{
		"names the scope":      {response(403, `Bearer error="insufficient_scope", scope="app.read"`), "app.read"},
		"several scopes":       {response(403, `Bearer error="insufficient_scope", scope="iam.read app.read"`), "iam.read app.read"},
		"among other schemes":  {response(403, `Basic realm="x"`, `Bearer error="insufficient_scope", scope="global"`), "global"},
		"another error":        {response(403, `Bearer error="invalid_token", scope="app.read"`), ""},
		"no challenge":         {response(403), ""},
		"not a refusal":        {response(401, `Bearer error="insufficient_scope", scope="app.read"`), ""},
		"no scope in the hint": {response(403, `Bearer error="insufficient_scope"`), ""},
	} {
		if got := MissingScope(test.res); got != test.want {
			t.Errorf("%s: MissingScope = %q, want %q", name, got, test.want)
		}
	}
}

func TestLoginWithScopeHintAddsToALoginWhoseScopesAreKnown(t *testing.T) {
	if got := loginWithScopeHint(nil, "cms.read", "app.read"); got != `enonic login --add-scope "app.read"` {
		t.Errorf("unexpected hint %q", got)
	}
	if got := loginWithScopeHint(nil, "", "app.read"); got != `enonic login --scope "app.read"` {
		t.Errorf("a login of unknown scopes cannot be added to, got %q", got)
	}
}

func TestLoginWithScopeHintNamesTheEnvironmentChosenWithTheFlag(t *testing.T) {
	flagged := &remote.RemoteData{Name: "prod", Source: remote.SOURCE_FLAG}
	if got := loginWithScopeHint(flagged, "cms.read", "app.read"); got != `enonic login --env prod --add-scope "app.read"` {
		t.Errorf("unexpected hint %q", got)
	}
	active := &remote.RemoteData{Name: "stage", Source: "enonic env use"}
	if got := loginWithScopeHint(active, "", "app.read"); got != `enonic login --scope "app.read"` {
		t.Errorf("the active environment needs no flag, got %q", got)
	}
}

func TestScopeWithAddedIsTheLoginsScopesAndTheNewOnes(t *testing.T) {
	setupTokenTest(t, true)
	target := envTarget(t, "prod", "https://xp.example.com")
	if _, err := ScopeWithAdded(target, "app.read"); err == nil || !strings.Contains(err.Error(), "--scope") {
		t.Fatalf("without a login: %v", err)
	}

	token := validToken("at")
	if err := SaveAccessToken(target, token); err != nil {
		t.Fatal(err)
	}
	if _, err := ScopeWithAdded(target, "app.read"); err == nil || !strings.Contains(err.Error(), "not known") {
		t.Fatalf("a login of unknown scopes: %v", err)
	}

	token.Scope = "cms.read app.read"
	if err := SaveAccessToken(target, token); err != nil {
		t.Fatal(err)
	}
	scope, err := ScopeWithAdded(target, "cms,app.read")
	if err != nil {
		t.Fatal(err)
	}
	if scope != "cms.read app.read cms" {
		t.Errorf("unexpected scope %q", scope)
	}
}

// revocationServer records the revocation requests it gets and answers them with the status
func revocationServer(t *testing.T, status int) (*httptest.Server, *[]*http.Request) {
	var requests []*http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		requests = append(requests, r)
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func TestRevokeLoginPostsTheRefreshTokenAsAForm(t *testing.T) {
	server, requests := revocationServer(t, 200)
	token := &AccessToken{TokenEndpoint: server.URL + "/token", RefreshToken: "rt-old", RevocationEndpoint: server.URL + "/revoke"}

	if !RevokeLogin(http.DefaultClient, token, nil) {
		t.Fatal("expected the login to be revoked")
	}
	if len(*requests) != 1 {
		t.Fatalf("got %d requests", len(*requests))
	}
	r := (*requests)[0]
	if r.Method != http.MethodPost || r.URL.Path != "/revoke" || r.URL.RawQuery != "" {
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
	}
	if r.PostForm.Get("token") != "rt-old" || r.PostForm.Get("client_id") != CLI_CLIENT_ID {
		t.Errorf("unexpected form %v", r.PostForm)
	}
}

func TestRevokeLoginUsesTheDiscoveredEndpointOfTheSameTokenEndpoint(t *testing.T) {
	server, requests := revocationServer(t, 200)
	token := &AccessToken{TokenEndpoint: server.URL + "/token", RefreshToken: "rt-old"}

	if RevokeLogin(http.DefaultClient, token, &OAuthEndpoints{Token: "https://other.example.com/token", Revocation: server.URL + "/revoke"}) {
		t.Error("another authorization server's endpoint must not get the refresh token")
	}
	if RevokeLogin(http.DefaultClient, token, &OAuthEndpoints{Token: server.URL + "/token"}) {
		t.Error("no endpoint, nothing to revoke at")
	}
	if len(*requests) != 0 {
		t.Fatalf("got %d requests", len(*requests))
	}
	if !RevokeLogin(http.DefaultClient, token, &OAuthEndpoints{Token: server.URL + "/token", Revocation: server.URL + "/revoke"}) {
		t.Error("expected the login to be revoked")
	}
}

func TestRevokeLoginThatFailsOrHasNothingToRevokeIsQuiet(t *testing.T) {
	server, requests := revocationServer(t, 503)
	if RevokeLogin(http.DefaultClient, &AccessToken{TokenEndpoint: server.URL + "/token", RefreshToken: "rt",
		RevocationEndpoint: server.URL + "/revoke"}, nil) {
		t.Error("a refusal is not a revocation")
	}
	if len(*requests) != 1 {
		t.Fatalf("got %d requests", len(*requests))
	}
	if RevokeLogin(http.DefaultClient, &AccessToken{TokenEndpoint: server.URL + "/token", RevocationEndpoint: server.URL + "/revoke"}, nil) {
		t.Error("a login without a refresh token has nothing to revoke")
	}
	if RevokeLogin(http.DefaultClient, nil, nil) {
		t.Error("no login")
	}
	if RevokeLogin(http.DefaultClient, &AccessToken{TokenEndpoint: "http://127.0.0.1:1/token", RefreshToken: "rt",
		RevocationEndpoint: "http://127.0.0.1:1/revoke"}, nil) {
		t.Error("an unreachable server")
	}
	if len(*requests) != 1 {
		t.Fatalf("got %d requests", len(*requests))
	}
}

func TestMayRevokeAt(t *testing.T) {
	for _, test := range []struct {
		endpoint, tokenEndpoint string
		want                    bool
	}{
		{"https://idp.example.com/revoke", "https://xp.example.com/token", true},
		{"http://localhost:8080/revoke", "http://localhost:8080/token", true},
		{"http://127.0.0.1:8080/revoke", "https://xp.example.com/token", true},
		{"http://[::1]:8080/revoke", "https://xp.example.com/token", true},
		{"http://xp.example.com:4848/revoke", "http://xp.example.com:4848/token", true},
		{"http://xp.example.com/revoke", "https://xp.example.com/token", false},
		{"http://other.example.com/revoke", "http://xp.example.com/token", false},
		{"https://idp.example.com/revoke?token=x", "https://idp.example.com/token", false},
		{"ftp://idp.example.com/revoke", "https://idp.example.com/token", false},
		{"", "https://idp.example.com/token", false},
	} {
		if got := mayRevokeAt(test.endpoint, test.tokenEndpoint); got != test.want {
			t.Errorf("mayRevokeAt(%q, %q) = %v", test.endpoint, test.tokenEndpoint, got)
		}
	}
}

func TestTheRevocationEndpointIsKeptWithTheLoginAndAcrossRefresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jsonResponse(w, 200, map[string]interface{}{"access_token": "at2", "expires_in": 3600})
	}))
	defer server.Close()
	endpoints := &OAuthEndpoints{Token: server.URL + "/token", Revocation: server.URL + "/revoke"}
	token, err := newLoginToken(endpoints, &tokenResponse{AccessToken: "at", RefreshToken: "rt"})
	if err != nil {
		t.Fatal(err)
	}
	if token.RevocationEndpoint != server.URL+"/revoke" {
		t.Fatalf("unexpected endpoint %q", token.RevocationEndpoint)
	}
	refreshed, err := refreshAccessToken(http.DefaultClient, token)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.RevocationEndpoint != server.URL+"/revoke" {
		t.Fatalf("unexpected endpoint after refresh %q", refreshed.RevocationEndpoint)
	}
}

func TestScopesAShellWouldActOnAreLeftOut(t *testing.T) {
	injected := "$(printf${IFS}INJECTED)"
	res := &http.Response{StatusCode: 403, Header: http.Header{
		"Www-Authenticate": {`Bearer error="insufficient_scope", scope="` + injected + ` app.read"`}}}
	if got := MissingScope(res); got != "app.read" {
		t.Errorf("MissingScope = %q", got)
	}
	res.Header.Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+injected+`"`)
	if got := MissingScope(res); got != "" {
		t.Errorf("MissingScope = %q", got)
	}
	if got := loginWithScopeHint(nil, "cms.read", "app.read `id` a;b a\"b"); got != `enonic login --add-scope "app.read"` {
		t.Errorf("unexpected hint %q", got)
	}
}

func TestLoginThatIsToldNoScopeHasTheScopesItAskedFor(t *testing.T) {
	endpoints := &OAuthEndpoints{Token: "https://xp/token", Scope: "cms.read"}
	token, err := newLoginToken(endpoints, &tokenResponse{AccessToken: "at"})
	if err != nil {
		t.Fatal(err)
	}
	if token.Scope != "cms.read" {
		t.Errorf("unexpected scope %q", token.Scope)
	}
	token, _ = newLoginToken(&OAuthEndpoints{Token: "https://xp/token"}, &tokenResponse{AccessToken: "at"})
	if token.Scope != CLI_SCOPE {
		t.Errorf("unexpected default scope %q", token.Scope)
	}
	token, _ = newLoginToken(endpoints, &tokenResponse{AccessToken: "at", Scope: "app.read"})
	if token.Scope != "app.read" {
		t.Errorf("the granted scope stands, got %q", token.Scope)
	}
}

func TestRevokeLoginDoesNotFollowARedirect(t *testing.T) {
	elsewhere := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere++
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/revoke", http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	token := &AccessToken{RefreshToken: "rt1", TokenEndpoint: server.URL + "/token", RevocationEndpoint: server.URL + "/revoke"}
	if RevokeLogin(http.DefaultClient, token, nil) {
		t.Fatal("a redirect is not a revocation")
	}
	if elsewhere != 0 {
		t.Fatal("the refresh token was replayed to the redirect's target")
	}
}
