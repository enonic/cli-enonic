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

// UseTarget takes the client id and the audience the target's environment keeps. CLI_CLIENT_ID_ENV_VAR and
// CLI_AUDIENCE_ENV_VAR come first when set
func (e *OAuthEndpoints) UseTarget(target *remote.RemoteData) {
	if target == nil {
		return
	}
	if target.ClientId != "" && strings.TrimSpace(os.Getenv(CLI_CLIENT_ID_ENV_VAR)) == "" {
		e.ClientId = target.ClientId
	}
	if target.Audience != "" && cliAudience() == "" {
		e.Audience = target.Audience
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
const CLI_SCOPE = "global"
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
	// DpopAlgs are the algorithms the authorization server takes DPoP proofs in (RFC 9449), none if it does
	// not offer DPoP
	DpopAlgs []string
	// Dpop is the key to bind the login to, nil for a login with a bearer token
	Dpop *DpopKey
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

// OffersDpop tells whether the authorization server takes the proofs the CLI signs
func (e *OAuthEndpoints) OffersDpop() bool {
	for _, alg := range e.DpopAlgs {
		if alg == DPOP_ALG {
			return true
		}
	}
	return false
}

// Access token obtained through device login, kept per management endpoint. The key of a login bound to one
// (RFC 9449) is kept in the keychain or in this file, see DPOP_KEY_STORE_ENV_VAR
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
	// TokenType is DPOP_TOKEN_TYPE for a login bound to a key (RFC 9449), empty for a bearer token
	TokenType string `json:"tokenType,omitempty"`
	// DpopKeyStore is where the key of a bound login is kept: DPOP_KEY_STORE_KEYCHAIN or DPOP_KEY_STORE_FILE
	DpopKeyStore string `json:"dpopKeyStore,omitempty"`
	// DpopKeyId is what the key of a bound login is filed under when it is kept outside this file, e.g. the
	// account of its keychain entry. Each login has its own
	DpopKeyId string `json:"dpopKeyId,omitempty"`
	// DpopKey is the private key of a bound login as PKCS #8 in PEM, when it is kept in this file
	DpopKey string `json:"dpopKey,omitempty"`

	// dpop is the key of a bound login once it is read from its store
	dpop *DpopKey
}

// clientId is the client id the login is refreshed and ended with: the one it was issued to
func (t *AccessToken) clientId() string {
	if t.ClientId != "" {
		return t.ClientId
	}
	return CLI_CLIENT_ID
}

// IsDpop tells whether the login is bound to a key, so its tokens are sent with a proof signed by it
func (t *AccessToken) IsDpop() bool {
	return strings.EqualFold(t.TokenType, DPOP_TOKEN_TYPE)
}

// DpopKeyStoreLabel says where the key of a bound login is kept, for messages
func (t *AccessToken) DpopKeyStoreLabel() string {
	return dpopKeyStoreLabel(t.DpopKeyStore)
}

// authorization is the Authorization header value the access token is sent with
func (t *AccessToken) authorization() string {
	if t.IsDpop() {
		return DPOP_TOKEN_TYPE + " " + t.AccessToken
	}
	return "Bearer " + t.AccessToken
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
	TokenType    string `json:"token_type"`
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
	return postSignedForm(client, endpoint, form, nil, target)
}

// postSignedForm is postForm with a DPoP proof signed by the key, if there is one. A proof the server refuses
// is signed again, once, with the time the server's Date header tells
func postSignedForm(client *http.Client, endpoint string, form url.Values, key *DpopKey, target interface{}) error {
	if key != nil {
		client = withDpopTransport(client)
	}
	for corrected := false; ; corrected = true {
		req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if key != nil {
			req = withDpopKey(req, key)
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		unexpected := fmt.Errorf("unexpected response from %s: %s", endpoint, res.Status)
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
			res.Body.Close()
			return unexpected
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return err
		}
		if res.StatusCode < 200 || res.StatusCode > 299 {
			var oauthErr oauthError
			if json.Unmarshal(body, &oauthErr) != nil || oauthErr.Error == "" {
				return unexpected
			}
			if key != nil && !corrected && oauthErr.Error == invalidDpopProof && correctDpopClock(res) {
				continue
			}
		}
		return json.NewDecoder(bytes.NewReader(body)).Decode(target)
	}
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
		if err := postSignedForm(client, endpoints.Token, form, endpoints.Dpop, &res); err != nil {
			return nil, err
		}
		switch res.Error {
		case "":
			return completeLogin(client, endpoints, &res)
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

// MissingScope is the scope a refused request needs, from the Bearer or DPoP challenge of the response (RFC 6750
// section 3.1: error="insufficient_scope" with the scope to ask for), or empty string when the response does not
// say
func MissingScope(res *http.Response) string {
	if res.StatusCode != http.StatusForbidden {
		return ""
	}
	for _, scheme := range []string{"Bearer", DPOP_TOKEN_TYPE} {
		for _, header := range res.Header.Values("WWW-Authenticate") {
			if params, ok := challengeParams(header, scheme); ok && params["error"] == "insufficient_scope" {
				return plainScopes(params["scope"])
			}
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
// environment chosen with --env, which the next command would not know of, and --dpop for a login that is bound
// to a key
func loginWithScopeHint(target *remote.RemoteData, held, missing string) string {
	env := ""
	if target != nil && target.Source == remote.SOURCE_FLAG && remote.ValidEnvName(target.Name) {
		env = " --env " + target.Name
	}
	option := "--add-scope"
	if strings.TrimSpace(held) == "" {
		option = "--scope"
	}
	// a login bound to a key is replaced by one that is bound too
	dpop := ""
	if target != nil && target.Url != nil {
		if _, token := storedToken(target); token != nil && token.IsDpop() {
			dpop = " --dpop"
		}
	}
	return fmt.Sprintf("enonic login%s%s %s \"%s\"", env, dpop, option, plainScopes(missing))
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

// refreshAccessToken gets a new access token for the login. A bound login needs its key read: the refresh is
// only taken with a proof signed by it
func refreshAccessToken(client *http.Client, token *AccessToken) (*AccessToken, error) {
	if token.RefreshToken == "" {
		return nil, &loginRejectedError{errors.New("access token expired")}
	}
	if token.IsDpop() && token.dpop == nil {
		return nil, errors.New("the DPoP key of the login is not read")
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {token.RefreshToken},
		"client_id":     {token.clientId()},
	}
	setTarget(form, token.Resource, token.Audience)
	var res tokenResponse
	if err := postSignedForm(client, token.TokenEndpoint, form, token.dpop, &res); err != nil {
		return nil, err
	}
	if res.Error == invalidDpopProof {
		// the proof was refused, e.g. for its time, not the login
		return nil, res.asError()
	}
	if res.Error != "" {
		return nil, &loginRejectedError{res.asError()}
	}
	if token.IsDpop() && !strings.EqualFold(res.TokenType, DPOP_TOKEN_TYPE) {
		return nil, fmt.Errorf("the server answered with a token of type '%s' for a login bound to a DPoP key", res.TokenType)
	}
	refreshed, err := newAccessToken(&OAuthEndpoints{Token: token.TokenEndpoint, Resource: token.Resource, Audience: token.Audience,
		Revocation: token.RevocationEndpoint, ClientId: token.clientId()}, &res)
	if err != nil {
		return nil, err
	}
	refreshed.TokenType = token.TokenType
	refreshed.DpopKeyStore = token.DpopKeyStore
	refreshed.DpopKeyId = token.DpopKeyId
	refreshed.DpopKey = token.DpopKey
	refreshed.dpop = token.dpop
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
	if err != nil {
		return nil, err
	}
	if token.Scope == "" {
		token.Scope = NormalizeScope(endpoints.RequestedScope())
	}
	if endpoints.Dpop != nil {
		if !strings.EqualFold(res.TokenType, DPOP_TOKEN_TYPE) {
			return nil, fmt.Errorf("%w: it answered with a token of type '%s'", ErrLoginNotBound, res.TokenType)
		}
		token.TokenType = DPOP_TOKEN_TYPE
		token.dpop = endpoints.Dpop
	}
	return token, nil
}

// ErrLoginNotBound is a login asked for with a DPoP key that the server answered without binding it to the key
var ErrLoginNotBound = errors.New("the authorization server did not bind the login to the DPoP key")

// completeLogin is the token of a new login from the token endpoint's answer. A login that was to be bound to a
// key and is not, is not kept: it is ended at the server, as far as the server takes that
func completeLogin(client *http.Client, endpoints *OAuthEndpoints, res *tokenResponse) (*AccessToken, error) {
	token, err := newLoginToken(endpoints, res)
	if errors.Is(err, ErrLoginNotBound) {
		RevokeLogin(client, &AccessToken{TokenEndpoint: endpoints.Token, RefreshToken: res.RefreshToken,
			RevocationEndpoint: endpoints.Revocation, ClientId: endpoints.clientId()}, nil)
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

// readTokenQuietly is readToken without a word about a file that cannot be read
func readTokenQuietly(path string) *AccessToken {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var token AccessToken
	if json.Unmarshal(data, &token) != nil {
		return nil
	}
	return &token
}

func writeToken(path string, token *AccessToken) error {
	data, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data, 0600)
}

// writeFileAtomic writes a token file, swapped in tests
var writeFileAtomic = util.WriteFileAtomic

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
	// the key of the new login is kept first, under an id of its own, and the key of the login it replaces is
	// forgotten last: whether the file is written or not, the login in it has its key
	keptNow := false
	if token.IsDpop() && token.DpopKeyStore == "" {
		if token.dpop == nil {
			return errors.New("the login is bound to a DPoP key that is not there to keep")
		}
		if err := storeDpopKey(path, token); err != nil {
			return err
		}
		keptNow = true
	}
	var replaced *AccessToken
	err = withTokenLock(path, func() error {
		replaced = readTokenQuietly(path)
		return writeToken(path, token)
	})
	if err != nil {
		if keptNow {
			forgetDpopKey(token)
			token.DpopKeyStore, token.DpopKeyId, token.DpopKey = "", "", ""
		}
		return err
	}
	if replaced != nil && !sameDpopKey(replaced, token) {
		forgetDpopKey(replaced)
	}
	return nil
}

// RemoveAccessToken returns false if there was no login for the target
func RemoveAccessToken(target *remote.RemoteData) (bool, error) {
	path, err := tokenFile(target)
	if err != nil {
		return false, err
	}
	var removed *AccessToken
	err = withTokenLock(path, func() error {
		removed = readTokenQuietly(path)
		return os.Remove(path)
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	forgetDpopKey(removed)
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
	if login := activeLogin(c, target); login != nil {
		return login.AccessToken
	}
	return ""
}

// activeLogin is the login of the target with a valid access token, refreshed if needed, and with its key if
// it is bound to one, or nil if there is no login or beta is off
func activeLogin(c *cli.Context, target *remote.RemoteData) *AccessToken {
	if !util.IsBeta() {
		return nil
	}
	path, token := storedToken(target)
	if token == nil || !readLoginKey(path, token) {
		return nil
	}
	if token.isExpired() {
		return renewLogin(c, path, token)
	}
	return token
}

// forceRefreshAccessToken refreshes the access token even if it has not expired, for one that was refused,
// e.g. because XP restarted with a new in-memory signing key. Returns empty string if there is no login or
// the refresh fails
func forceRefreshAccessToken(c *cli.Context, target *remote.RemoteData) string {
	if login := forceRefreshLogin(c, target); login != nil {
		return login.AccessToken
	}
	return ""
}

// forceRefreshLogin is forceRefreshAccessToken that gives the whole login, nil if there is none or the refresh
// fails
func forceRefreshLogin(c *cli.Context, target *remote.RemoteData) *AccessToken {
	if !util.IsBeta() {
		return nil
	}
	path, token := storedToken(target)
	if token == nil {
		return nil
	}
	return renewLogin(c, path, token)
}

// readLoginKey reads the key of a login bound to one from its store. Without the key the login is of no use,
// and only logging in again helps: the command ends saying so
func readLoginKey(path string, token *AccessToken) bool {
	if !token.IsDpop() || token.dpop != nil {
		return true
	}
	key, err := loadDpopKey(token)
	if err != nil {
		fmt.Fprintf(os.Stderr, "The DPoP key of the login to %s cannot be read: %v.\nRun 'enonic login --dpop' to log in again.\n",
			token.Resource, err)
		exit(1)
		return false
	}
	token.dpop = key
	return true
}

// renewAccessToken refreshes the token and stores the result. The file is read again before writing, so a
// login removed or replaced meanwhile by another command is kept
func renewAccessToken(c *cli.Context, path string, token *AccessToken) string {
	if login := renewLogin(c, path, token); login != nil {
		return login.AccessToken
	}
	return ""
}

// renewLogin is renewAccessToken that gives the whole login, nil if the refresh fails
func renewLogin(c *cli.Context, path string, token *AccessToken) *AccessToken {
	if !readLoginKey(path, token) {
		return nil
	}
	refreshed, err := refreshAccessToken(OAuthClient(c), token)

	// whether the file still holds the login that was refreshed is looked at, and acted on, under the file's
	// lock: a login made meanwhile by another command is kept
	unchanged := func() *AccessToken {
		if current := readToken(path); current != nil && current.RefreshToken == token.RefreshToken {
			return current
		}
		return nil
	}
	var rejected *loginRejectedError
	if errors.As(err, &rejected) {
		fmt.Fprintf(os.Stderr, "Login to %s has expired (%v). Run 'enonic login' to log in again.\n", token.Resource, err)
		var removed *AccessToken
		withTokenLock(path, func() error {
			if current := unchanged(); current != nil {
				if err := os.Remove(path); err == nil || errors.Is(err, os.ErrNotExist) {
					removed = current
				}
			}
			return nil
		})
		forgetDpopKey(removed)
		return nil
	} else if err != nil {
		// the login may still be good once the authorization server is reachable, so keep it, and don't fall
		// back to password authentication
		fmt.Fprintf(os.Stderr, "Could not refresh the login to %s: %v\n", token.Resource, err)
		exit(1)
		return nil
	}
	err = withTokenLock(path, func() error {
		if unchanged() != nil {
			return writeToken(path, refreshed)
		}
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Could not save refreshed access token: %v\n", err)
	}
	return refreshed
}
