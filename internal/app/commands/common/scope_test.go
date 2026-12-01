package common

import (
	"cli-enonic/internal/app/commands/remote"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNormalizeScope(t *testing.T) {
	for given, want := range map[string]string{
		"":                           "",
		"read:admin":                 "read:admin",
		"read:content repo":          "read:content repo",
		"read:content,repo":          "read:content repo",
		" read:content , repo  repo": "read:content repo",
	} {
		if got := NormalizeScope(given); got != want {
			t.Errorf("NormalizeScope(%q) = %q, want %q", given, got, want)
		}
	}
	if got := NormalizeScope("read:content", "repo read:content"); got != "read:content repo" {
		t.Errorf("unexpected union %q", got)
	}
}

func TestRequestedScopeDefaultsToEverything(t *testing.T) {
	if got := (&OAuthEndpoints{}).RequestedScope(); got != CLI_SCOPE {
		t.Errorf("unexpected default scope %q", got)
	}
	if got := (&OAuthEndpoints{Scope: "read:admin"}).RequestedScope(); got != "read:admin" {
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
					"scope": "read:content"})
			default:
				jsonResponse(w, 200, map[string]interface{}{"access_token": "at2", "expires_in": 3600})
			}
		}
	}))
	defer server.Close()
	endpoints := &OAuthEndpoints{DeviceAuthorization: server.URL + "/device/code", Token: server.URL + "/token",
		Scope: "read:content repo"}

	code, err := StartDeviceLogin(http.DefaultClient, endpoints)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "read:content repo" {
		t.Fatalf("asked for scope %q", asked)
	}
	token, err := PollDeviceLogin(http.DefaultClient, endpoints, code)
	if err != nil {
		t.Fatal(err)
	}
	if token.Scope != "read:content" {
		t.Fatalf("the user kept one scope, the login has %q", token.Scope)
	}

	refreshed, err := refreshAccessToken(http.DefaultClient, token)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Scope != "read:content" {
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
		"names the scope":      {response(403, `Bearer error="insufficient_scope", scope="repo"`), "repo"},
		"several scopes":       {response(403, `Bearer error="insufficient_scope", scope="read:repo repo"`), "read:repo repo"},
		"among other schemes":  {response(403, `Basic realm="x"`, `Bearer error="insufficient_scope", scope="system"`), "system"},
		"another error":        {response(403, `Bearer error="invalid_token", scope="repo"`), ""},
		"no challenge":         {response(403), ""},
		"not a refusal":        {response(401, `Bearer error="insufficient_scope", scope="repo"`), ""},
		"no scope in the hint": {response(403, `Bearer error="insufficient_scope"`), ""},
	} {
		if got := MissingScope(test.res); got != test.want {
			t.Errorf("%s: MissingScope = %q, want %q", name, got, test.want)
		}
	}
}

func TestLoginWithScopeHintKeepsTheScopesTheLoginHas(t *testing.T) {
	if got := loginWithScopeHint(nil, "read:content", "repo"); got != `enonic login --scope "read:content repo"` {
		t.Errorf("unexpected hint %q", got)
	}
	if got := loginWithScopeHint(nil, "", "repo"); got != `enonic login --scope "repo"` {
		t.Errorf("unexpected hint %q", got)
	}
	if got := loginWithScopeHint(nil, "read:admin repo", "repo"); got != `enonic login --scope "read:admin repo"` {
		t.Errorf("unexpected hint %q", got)
	}
}

func TestLoginWithScopeHintNamesTheEnvironmentChosenWithTheFlag(t *testing.T) {
	flagged := &remote.RemoteData{Name: "prod", Source: remote.SOURCE_FLAG}
	if got := loginWithScopeHint(flagged, "read:content", "repo"); got != `enonic login --env prod --scope "read:content repo"` {
		t.Errorf("unexpected hint %q", got)
	}
	active := &remote.RemoteData{Name: "stage", Source: "enonic env use"}
	if got := loginWithScopeHint(active, "", "repo"); got != `enonic login --scope "repo"` {
		t.Errorf("the active environment needs no flag, got %q", got)
	}
}

func TestScopesAShellWouldActOnAreLeftOut(t *testing.T) {
	injected := "$(printf${IFS}INJECTED)"
	res := &http.Response{StatusCode: 403, Header: http.Header{
		"Www-Authenticate": {`Bearer error="insufficient_scope", scope="` + injected + ` repo"`}}}
	if got := MissingScope(res); got != "repo" {
		t.Errorf("MissingScope = %q", got)
	}
	res.Header.Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+injected+`"`)
	if got := MissingScope(res); got != "" {
		t.Errorf("MissingScope = %q", got)
	}
	if got := loginWithScopeHint(nil, "read:content `id` a;b a\"b", "repo"); got != `enonic login --scope "read:content repo"` {
		t.Errorf("unexpected hint %q", got)
	}
}

func TestLoginThatIsToldNoScopeHasTheScopesItAskedFor(t *testing.T) {
	endpoints := &OAuthEndpoints{Token: "https://xp/token", Scope: "read:content"}
	token, err := newLoginToken(endpoints, &tokenResponse{AccessToken: "at"})
	if err != nil {
		t.Fatal(err)
	}
	if token.Scope != "read:content" {
		t.Errorf("unexpected scope %q", token.Scope)
	}
	token, _ = newLoginToken(&OAuthEndpoints{Token: "https://xp/token"}, &tokenResponse{AccessToken: "at"})
	if token.Scope != CLI_SCOPE {
		t.Errorf("unexpected default scope %q", token.Scope)
	}
	token, _ = newLoginToken(endpoints, &tokenResponse{AccessToken: "at", Scope: "repo"})
	if token.Scope != "repo" {
		t.Errorf("the granted scope stands, got %q", token.Scope)
	}
}
