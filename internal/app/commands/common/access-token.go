package common

import (
	"bytes"
	"cli-enonic/internal/app/commands/remote"
	"cli-enonic/internal/app/util"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/urfave/cli"
)

// XP registers the Enonic CLI under this client id with the system ID provider (XP 8.2+)
const CLI_CLIENT_ID = "enonic-cli"

// CLI_CLIENT_ID_ENV_VAR names another client id to log in with, for an authorization server where the CLI is
// registered under an id of that server's choosing, such as Auth0
const CLI_CLIENT_ID_ENV_VAR = "ENONIC_CLI_CLIENT_ID"

// CLI_AUDIENCE_ENV_VAR names the API to ask a token for as `audience`, in place of the RFC 8707 `resource`, for an
// authorization server that takes the one and not the other on some endpoint, such as Auth0's device code endpoint
const CLI_AUDIENCE_ENV_VAR = "ENONIC_CLI_AUDIENCE"

func cliAudience() string {
	return strings.TrimSpace(os.Getenv(CLI_AUDIENCE_ENV_VAR))
}

// setTarget names what the token is for: the audience when there is one, the resource otherwise
func setTarget(values url.Values, resource, audience string) {
	if audience != "" {
		values.Set("audience", audience)
	} else if resource != "" {
		values.Set("resource", resource)
	}
}

func cliClientId() string {
	if id := strings.TrimSpace(os.Getenv(CLI_CLIENT_ID_ENV_VAR)); id != "" {
		return id
	}
	return CLI_CLIENT_ID
}

// CLI_SCOPE is the scope the CLI asks for when 'enonic login' names none: XP's scope for everything, which its
// management APIs accept for every operation
const CLI_SCOPE = "full"
const DEVICE_CODE_GRANT_TYPE = "urn:ietf:params:oauth:grant-type:device_code"

// OAuthEndpoints are where device login runs and where its token is refreshed
type OAuthEndpoints struct {
	// Authorization is the authorization endpoint for browser login (authorization code with PKCE), empty if
	// the server does not offer it
	Authorization string
	// DeviceAuthorization is the device authorization endpoint for device login, empty if the server does not
	// offer it
	DeviceAuthorization string
	Token               string
	// Revocation is the revocation endpoint (RFC 7009), where a login that is replaced or logged out is ended,
	// empty if the server does not name one
	Revocation string
	// Resource is the management endpoint the token is asked for (RFC 8707), empty for the ID provider's
	// default audience
	Resource string
	// Scope is the space separated scopes to ask for, CLI_SCOPE when empty
	Scope string
	// ClientId is the client id to log in with, CLI_CLIENT_ID when empty
	ClientId string
	// Audience is asked for in place of Resource when set
	Audience string
}

func (e *OAuthEndpoints) clientId() string {
	if e.ClientId != "" {
		return e.ClientId
	}
	return CLI_CLIENT_ID
}

// Access token obtained through device login, kept per management endpoint
type AccessToken struct {
	TokenEndpoint string `json:"tokenEndpoint"`
	Resource      string `json:"resource,omitempty"`
	AccessToken   string `json:"accessToken"`
	RefreshToken  string `json:"refreshToken,omitempty"`
	ExpiresAt     int64  `json:"expiresAt"`
	// Scope is the space separated scopes the login was granted, empty when the server did not say
	Scope string `json:"scope,omitempty"`
	// RevocationEndpoint is where the login is ended, empty when the server named none at login
	RevocationEndpoint string `json:"revocationEndpoint,omitempty"`
	// ClientId is the client id the login was issued to, empty for one saved before it was kept
	ClientId string `json:"clientId,omitempty"`
	// Audience is the audience the login was asked for in place of the resource, empty when it was not
	Audience string `json:"audience,omitempty"`
}

// clientId is the client id the login is refreshed and ended with: the one it was issued to
func (t *AccessToken) clientId() string {
	if t.ClientId != "" {
		return t.ClientId
	}
	return CLI_CLIENT_ID
}

func (t *AccessToken) isExpired() bool {
	return time.Now().Add(time.Minute).Unix() > t.ExpiresAt
}

// RequestedScope is the space separated scopes a login asks for
func (e *OAuthEndpoints) RequestedScope() string {
	if strings.TrimSpace(e.Scope) == "" {
		return CLI_SCOPE
	}
	return e.Scope
}

// NormalizeScope turns scopes given separated by spaces or commas into the space separated form of a request,
// without duplicates and in the order given
func NormalizeScope(scopes ...string) string {
	var result []string
	seen := make(map[string]bool)
	for _, given := range scopes {
		for _, scope := range strings.FieldsFunc(given, func(r rune) bool { return r == ' ' || r == ',' }) {
			if !seen[scope] {
				seen[scope] = true
				result = append(result, scope)
			}
		}
	}
	return strings.Join(result, " ")
}

type DeviceCode struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationUri         string `json:"verification_uri"`
	VerificationUriComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type oauthError struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

func (e *oauthError) asError() error {
	if e.ErrorDescription != "" {
		return fmt.Errorf("%s: %s", e.Error, e.ErrorDescription)
	}
	return errors.New(e.Error)
}

type tokenResponse struct {
	oauthError
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

// RFC 8628 default when the server gives no interval
var defaultPollInterval = 5 * time.Second

// OAuthClient is the client for the ID provider's OAuth endpoints, with the same proxy and client
// certificate settings as requests to the management endpoint
func OAuthClient(c *cli.Context) *http.Client {
	client := &http.Client{Timeout: 30 * time.Second}
	if transport := newHttpTransport(c); transport != nil {
		client.Transport = transport
	}
	return client
}

// postForm decodes a JSON response into target. A response other than 2xx is an error unless it
// carries an OAuth error, which the caller handles
func postForm(client *http.Client, endpoint string, form url.Values, target interface{}) error {
	res, err := client.PostForm(endpoint, form)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	unexpected := fmt.Errorf("unexpected response from %s: %s", endpoint, res.Status)
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		return unexpected
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var oauthErr oauthError
		if json.Unmarshal(body, &oauthErr) != nil || oauthErr.Error == "" {
			return unexpected
		}
	}
	return json.NewDecoder(bytes.NewReader(body)).Decode(target)
}

func StartDeviceLogin(client *http.Client, endpoints *OAuthEndpoints) (*DeviceCode, error) {
	var res struct {
		oauthError
		DeviceCode
	}
	form := url.Values{"client_id": {endpoints.clientId()}, "scope": {endpoints.RequestedScope()}}
	setTarget(form, endpoints.Resource, endpoints.Audience)
	if err := postForm(client, endpoints.DeviceAuthorization, form, &res); err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, res.asError()
	}
	if res.DeviceCode.DeviceCode == "" {
		return nil, errors.New("no device code in response")
	}
	return &res.DeviceCode, nil
}

// PollDeviceLogin polls the token endpoint until the user approves or denies, or the device code expires
func PollDeviceLogin(client *http.Client, endpoints *OAuthEndpoints, code *DeviceCode) (*AccessToken, error) {
	interval := time.Duration(code.Interval) * time.Second
	if interval <= 0 {
		interval = defaultPollInterval
	}
	deadline := time.Now().Add(time.Duration(code.ExpiresIn) * time.Second)
	form := url.Values{
		"grant_type":  {DEVICE_CODE_GRANT_TYPE},
		"device_code": {code.DeviceCode},
		"client_id":   {endpoints.clientId()},
	}
	setTarget(form, endpoints.Resource, endpoints.Audience)
	for time.Now().Before(deadline) {
		time.Sleep(interval)

		var res tokenResponse
		if err := postForm(client, endpoints.Token, form, &res); err != nil {
			return nil, err
		}
		switch res.Error {
		case "":
			return newLoginToken(endpoints, &res)
		case "authorization_pending":
		case "slow_down":
			interval += defaultPollInterval
		default:
			return nil, res.asError()
		}
	}
	return nil, errors.New("device code expired")
}

// loginRejectedError is a refresh the authorization server refused, so the login cannot be used any more,
// unlike a failure to reach it
type loginRejectedError struct {
	err error
}

func (e *loginRejectedError) Error() string {
	return e.err.Error()
}

func (e *loginRejectedError) Unwrap() error {
	return e.err
}

// MissingScope is the scope a refused request needs, from the Bearer challenge of the response (RFC 6750 section
// 3.1: error="insufficient_scope" with the scope to ask for), or empty string when the response does not say
func MissingScope(res *http.Response) string {
	if res.StatusCode != http.StatusForbidden {
		return ""
	}
	for _, header := range res.Header.Values("WWW-Authenticate") {
		if params, ok := bearerChallengeParams(header); ok && params["error"] == "insufficient_scope" {
			return plainScopes(params["scope"])
		}
	}
	return ""
}

// plainScopePattern matches scopes of letters, digits and . _ : / - only. The server names the scopes, and RFC 6749
// lets a scope hold characters a shell acts on, like $ and `, so no other scope is shown or put in a command
var plainScopePattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)

// plainScopes is the normalized scopes without those that hold anything but letters, digits and . _ : / -
func plainScopes(scopes ...string) string {
	var plain []string
	for _, scope := range strings.Fields(NormalizeScope(scopes...)) {
		if plainScopePattern.MatchString(scope) {
			plain = append(plain, scope)
		}
	}
	return strings.Join(plain, " ")
}

// loginWithScopeHint is the command that adds the missing scopes to the target's login. A login whose scopes are
// not known cannot be added to, so the command then names the missing scopes as all it asks for. It names the
// environment chosen with --env, which the next command would not know of
func loginWithScopeHint(target *remote.RemoteData, held, missing string) string {
	env := ""
	if target != nil && target.Source == remote.SOURCE_FLAG && remote.ValidEnvName(target.Name) {
		env = " --env " + target.Name
	}
	option := "--add-scope"
	if strings.TrimSpace(held) == "" {
		option = "--scope"
	}
	return fmt.Sprintf("enonic login%s %s \"%s\"", env, option, plainScopes(missing))
}

// ScopeWithAdded is the scopes the target's login holds followed by the added ones, for a login that widens it
func ScopeWithAdded(target *remote.RemoteData, added string) (string, error) {
	_, token := storedToken(target)
	if token == nil {
		return "", fmt.Errorf("not logged in to %s, so there is no login to add a scope to. Use --scope", TargetLabel(target))
	}
	if token.Scope == "" {
		return "", fmt.Errorf("the scopes of the login to %s are not known. Name every scope it should have with --scope",
			TargetLabel(target))
	}
	return NormalizeScope(token.Scope, added), nil
}

// StoredAccessToken is the login stored for the target and its current url, or nil if there is none
func StoredAccessToken(target *remote.RemoteData) *AccessToken {
	_, token := storedToken(target)
	return token
}

// RevokeLogin ends the login at its authorization server (RFC 7009), so its refresh token is of no use once the
// CLI lets go of it. It reports whether the server took the request. The endpoint is the one the login was made
// with, or else the discovered one of the same token endpoint. A login without a refresh token or without an
// endpoint is left to expire
func RevokeLogin(client *http.Client, token *AccessToken, discovered *OAuthEndpoints) bool {
	if token == nil || token.RefreshToken == "" {
		return false
	}
	endpoint := token.RevocationEndpoint
	if endpoint == "" && discovered != nil && discovered.Token == token.TokenEndpoint {
		endpoint = discovered.Revocation
	}
	if !mayRevokeAt(endpoint, token.TokenEndpoint) {
		return false
	}
	// A redirect would replay the form, refresh token included, to a host that was never checked
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := direct.PostForm(endpoint, url.Values{"token": {token.RefreshToken}, "client_id": {token.clientId()}})
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusOK
}

// mayRevokeAt tells whether the refresh token may be posted to the revocation endpoint: over https, to this
// machine, or to the host the token endpoint is on, which gets the refresh token anyway
func mayRevokeAt(endpoint, tokenEndpoint string) bool {
	revocation, err := url.Parse(endpoint)
	if err != nil || revocation.Host == "" || revocation.RawQuery != "" {
		return false
	}
	switch revocation.Scheme {
	case "https":
		return true
	case "http":
		switch strings.ToLower(revocation.Hostname()) {
		case "localhost", "127.0.0.1", "::1":
			return true
		}
		issuing, err := url.Parse(tokenEndpoint)
		return err == nil && issuing.Scheme == "http" && strings.EqualFold(issuing.Host, revocation.Host)
	}
	return false
}

// exit ends the command, swapped in tests
var exit = os.Exit

func refreshAccessToken(client *http.Client, token *AccessToken) (*AccessToken, error) {
	if token.RefreshToken == "" {
		return nil, &loginRejectedError{errors.New("access token expired")}
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {token.RefreshToken},
		"client_id":     {token.clientId()},
	}
	setTarget(form, token.Resource, token.Audience)
	var res tokenResponse
	if err := postForm(client, token.TokenEndpoint, form, &res); err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, &loginRejectedError{res.asError()}
	}
	refreshed, err := newAccessToken(&OAuthEndpoints{Token: token.TokenEndpoint, Resource: token.Resource, Audience: token.Audience,
		Revocation: token.RevocationEndpoint, ClientId: token.clientId()}, &res)
	if err != nil {
		return nil, err
	}
	if refreshed.RefreshToken == "" {
		// the refresh token is returned unchanged for a while after it was issued
		refreshed.RefreshToken = token.RefreshToken
	}
	if refreshed.Scope == "" {
		refreshed.Scope = token.Scope
	}
	return refreshed, nil
}

// newLoginToken is the token of a new login. A response that names no scope granted the scopes asked for (RFC 6749
// section 5.1)
func newLoginToken(endpoints *OAuthEndpoints, res *tokenResponse) (*AccessToken, error) {
	token, err := newAccessToken(endpoints, res)
	if err == nil && token.Scope == "" {
		token.Scope = NormalizeScope(endpoints.RequestedScope())
	}
	return token, err
}

func newAccessToken(endpoints *OAuthEndpoints, res *tokenResponse) (*AccessToken, error) {
	if res.AccessToken == "" {
		return nil, errors.New("no access token in response")
	}
	return &AccessToken{
		TokenEndpoint: endpoints.Token,
		Resource:      endpoints.Resource,
		Audience:      endpoints.Audience,
		AccessToken:   res.AccessToken,
		RefreshToken:  res.RefreshToken,
		ExpiresAt:     time.Now().Add(time.Duration(res.ExpiresIn) * time.Second).Unix(),
		Scope:         NormalizeScope(res.Scope),

		RevocationEndpoint: endpoints.Revocation,
		ClientId:           endpoints.clientId(),
	}, nil
}

// Each login is kept in its own file under tokens/: <environment>.json, with the '/' of an Enonic Cloud name
// as '-', or url-<host>-<port>.json for a one-off ENONIC_CLI_REMOTE_URL. No two environments may share a file

var unsafeHostChars = regexp.MustCompile(`[^a-z0-9.-]`)

func tokenFile(target *remote.RemoteData) (string, error) {
	if target.Name != "" {
		if !remote.ValidEnvName(target.Name) {
			return "", fmt.Errorf("invalid environment name '%s'", target.Name)
		}
		return util.GetInEnonicDir("tokens", remote.TokenKey(target.Name)+".json"), nil
	}
	host := unsafeHostChars.ReplaceAllString(strings.ToLower(target.Url.Hostname()), "_")
	return util.GetInEnonicDir("tokens", fmt.Sprintf("%s%s-%s.json", remote.ONE_OFF_TOKEN_PREFIX, host, effectivePort(&target.Url.URL))), nil
}

// readToken returns the token stored in the file, or nil if there is none or it cannot be read
func readToken(path string) *AccessToken {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var token AccessToken
	if err := json.Unmarshal(data, &token); err != nil {
		fmt.Fprintf(os.Stderr, "Ignoring unreadable %s: %v\n", path, err)
		return nil
	}
	return &token
}

func writeToken(path string, token *AccessToken) error {
	data, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		return err
	}
	return util.WriteFileAtomic(path, data, 0600)
}

// mgmtKey is the management endpoint's resource identifier the way XP builds it: the origin without a default
// port, and the path without a trailing slash, empty for the root
func mgmtKey(mgmtUrl *url.URL) string {
	scheme := strings.ToLower(mgmtUrl.Scheme)
	host := mgmtUrl.Host
	if port := mgmtUrl.Port(); (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return fmt.Sprintf("%s://%s%s", scheme, host, strings.TrimRight(mgmtUrl.Path, "/"))
}

// TargetLabel names the target in messages: "<name> (<url>)", or the url for a one-off url
func TargetLabel(target *remote.RemoteData) string {
	if target.Name == "" {
		return target.Url.String()
	}
	return fmt.Sprintf("%s (%s)", target.Name, target.Url.String())
}

func SaveAccessToken(target *remote.RemoteData, token *AccessToken) error {
	path, err := tokenFile(target)
	if err != nil {
		return err
	}
	if token.Resource == "" {
		token.Resource = mgmtKey(&target.Url.URL)
	}
	return writeToken(path, token)
}

// RemoveAccessToken returns false if there was no login for the target
func RemoveAccessToken(target *remote.RemoteData) (bool, error) {
	path, err := tokenFile(target)
	if err != nil {
		return false, err
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// HasAccessToken reports whether a login is stored for the target and its current url
func HasAccessToken(target *remote.RemoteData) bool {
	_, token := storedToken(target)
	return token != nil
}

// storedToken is the login stored for the target, or nil if there is none or it was made for another url,
// e.g. after the environment's url was changed
func storedToken(target *remote.RemoteData) (string, *AccessToken) {
	path, err := tokenFile(target)
	if err != nil {
		return "", nil
	}
	token := readToken(path)
	if token == nil || token.Resource != mgmtKey(&target.Url.URL) {
		return path, nil
	}
	return path, token
}

// getAccessToken returns a valid access token for the target, refreshing it if needed, or empty string if
// there is no login or beta is off
func getAccessToken(c *cli.Context, target *remote.RemoteData) string {
	if !util.IsBeta() {
		return ""
	}
	path, token := storedToken(target)
	if token == nil {
		return ""
	}
	if token.isExpired() {
		return renewAccessToken(c, path, token)
	}
	return token.AccessToken
}

// forceRefreshAccessToken refreshes the access token even if it has not expired, for one that was refused,
// e.g. because XP restarted with a new in-memory signing key. Returns empty string if there is no login or
// the refresh fails
func forceRefreshAccessToken(c *cli.Context, target *remote.RemoteData) string {
	if !util.IsBeta() {
		return ""
	}
	path, token := storedToken(target)
	if token == nil {
		return ""
	}
	return renewAccessToken(c, path, token)
}

// renewAccessToken refreshes the token and stores the result. The file is read again before writing, so a
// login removed or replaced meanwhile by another command is kept
func renewAccessToken(c *cli.Context, path string, token *AccessToken) string {
	refreshed, err := refreshAccessToken(OAuthClient(c), token)

	current := readToken(path)
	unchanged := current != nil && current.RefreshToken == token.RefreshToken
	var rejected *loginRejectedError
	if errors.As(err, &rejected) {
		fmt.Fprintf(os.Stderr, "Login to %s has expired (%v). Run 'enonic login' to log in again.\n", token.Resource, err)
		if unchanged {
			os.Remove(path)
		}
		return ""
	} else if err != nil {
		// the login may still be good once the authorization server is reachable, so keep it, and don't fall
		// back to password authentication
		fmt.Fprintf(os.Stderr, "Could not refresh the login to %s: %v\n", token.Resource, err)
		exit(1)
		return ""
	}
	if unchanged {
		if err := writeToken(path, refreshed); err != nil {
			fmt.Fprintf(os.Stderr, "Could not save refreshed access token: %v\n", err)
		}
	}
	return refreshed.AccessToken
}
