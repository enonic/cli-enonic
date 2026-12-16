package common

import (
	"cli-enonic/internal/app/commands/remote"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/urfave/cli"
	"github.com/zalando/go-keyring"
)

func init() {
	// no test may touch the keychain of the machine it runs on
	keyring.MockInit()
}

// seenProof is a proof as a server reads it, once its signature holds for the key in its header
type seenProof struct {
	Jkt string
	Htm string
	Htu string
	Ath string
	Jti string
	Iat int64
}

// readProof checks a proof the way a server does, apart from what it is a proof for (RFC 9449 section 4.3): the
// type, the algorithm, a P-256 public key in the header and a signature that holds for it
func readProof(proof string) (*seenProof, error) {
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		return nil, errors.New("not a JWS in compact form")
	}
	var header struct {
		Typ string            `json:"typ"`
		Alg string            `json:"alg"`
		Jwk map[string]string `json:"jwk"`
	}
	if err := decodeSegment(parts[0], &header); err != nil {
		return nil, err
	}
	if header.Typ != "dpop+jwt" || header.Alg != "ES256" {
		return nil, fmt.Errorf("typ %q, alg %q", header.Typ, header.Alg)
	}
	if len(header.Jwk) != 4 || header.Jwk["kty"] != "EC" || header.Jwk["crv"] != "P-256" {
		return nil, fmt.Errorf("unexpected jwk %v", header.Jwk)
	}
	x, errX := base64.RawURLEncoding.DecodeString(header.Jwk["x"])
	y, errY := base64.RawURLEncoding.DecodeString(header.Jwk["y"])
	if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 {
		return nil, errors.New("x and y are not 32 bytes in base64url without padding")
	}
	public, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
	if err != nil {
		return nil, err
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) != 64 {
		return nil, errors.New("the signature is not R and S of 32 bytes each")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(public, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return nil, errors.New("the signature does not hold")
	}
	var claims struct {
		Jti string `json:"jti"`
		Htm string `json:"htm"`
		Htu string `json:"htu"`
		Ath string `json:"ath"`
		Iat int64  `json:"iat"`
	}
	if err := decodeSegment(parts[1], &claims); err != nil {
		return nil, err
	}
	thumbprint := sha256.Sum256([]byte(fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, header.Jwk["x"], header.Jwk["y"])))
	return &seenProof{Jkt: base64.RawURLEncoding.EncodeToString(thumbprint[:]), Htm: claims.Htm, Htu: claims.Htu,
		Ath: claims.Ath, Jti: claims.Jti, Iat: claims.Iat}, nil
}

func decodeSegment(segment string, target interface{}) error {
	data, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func athOf(accessToken string) string {
	sum := sha256.Sum256([]byte(accessToken))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func newTestKey(t *testing.T) *DpopKey {
	t.Helper()
	key, err := NewDpopKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// dpopXp answers as XP does to a login bound to a key: a token endpoint that binds the login to the key of the
// proof, and resources that take the access token only with a proof by that key. Every proof is good once, and
// for a minute around the server's own time
type dpopXp struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex

	// how far the server's clock is from this machine's
	clockOffset time.Duration
	// refuses every proof, whatever it says
	refuseProofs bool
	// the token type of the token endpoint's answer, DPoP when empty
	tokenType string
	// polls of the device code to answer with authorization_pending first
	pendingPolls int

	boundJkt    string
	accessToken string
	issued      int
	jtis        map[string]bool
	// the requests in the order they came: method, path and what they were answered with
	log []string
	// the proofs that were taken, of the token endpoint and of the resources
	tokenProofs    []*seenProof
	resourceProofs []*seenProof
	revoked        []string
	bodies         []string
	// the form of each token request and of each revocation
	tokenForms      []url.Values
	revocationForms []url.Values
}

func newDpopXp(t *testing.T) *dpopXp {
	xp := &dpopXp{t: t, jtis: make(map[string]bool)}
	xp.server = httptest.NewServer(http.HandlerFunc(xp.handle))
	t.Cleanup(xp.server.Close)
	t.Cleanup(func() { dpopClockOffset.Store(0) })
	return xp
}

func (xp *dpopXp) now() time.Time {
	return time.Now().Add(xp.clockOffset)
}

// bind makes the server hold a login bound to the key, with the access token as the one it takes
func (xp *dpopXp) bind(key *DpopKey, accessToken string) {
	xp.mu.Lock()
	defer xp.mu.Unlock()
	xp.boundJkt, xp.accessToken = key.Thumbprint(), accessToken
}

// issuedTokens is how many times the token endpoint has answered with tokens
func (xp *dpopXp) issuedTokens() int {
	xp.mu.Lock()
	defer xp.mu.Unlock()
	return xp.issued
}

func (xp *dpopXp) requests() string {
	xp.mu.Lock()
	defer xp.mu.Unlock()
	return strings.Join(xp.log, "\n")
}

// takeProof is the proof of the request if it is one for it: the method, the URL as the client sees it without
// query, the access token if there is one, the server's time, and not seen before
func (xp *dpopXp) takeProof(r *http.Request, accessToken string) (*seenProof, error) {
	values := r.Header.Values("DPoP")
	if len(values) != 1 {
		return nil, fmt.Errorf("%d DPoP headers", len(values))
	}
	proof, err := readProof(values[0])
	if err != nil {
		return nil, err
	}
	switch {
	case xp.refuseProofs:
		return nil, errors.New("refused")
	case proof.Htm != r.Method:
		return nil, fmt.Errorf("htm is %s", proof.Htm)
	case proof.Htu != xp.server.URL+r.URL.EscapedPath():
		return nil, fmt.Errorf("htu is %s", proof.Htu)
	case accessToken == "" && proof.Ath != "":
		return nil, errors.New("ath without an access token")
	case accessToken != "" && proof.Ath != athOf(accessToken):
		return nil, errors.New("ath is not the hash of the access token")
	case len(proof.Jti) < 22:
		return nil, errors.New("jti is shorter than 128 bits")
	case xp.jtis[proof.Jti]:
		return nil, errors.New("the proof was used before")
	}
	if age := xp.now().Unix() - proof.Iat; age > 60 || age < -60 {
		return nil, fmt.Errorf("iat is %d seconds from the server's time", age)
	}
	xp.jtis[proof.Jti] = true
	return proof, nil
}

func (xp *dpopXp) handle(w http.ResponseWriter, r *http.Request) {
	xp.mu.Lock()
	defer xp.mu.Unlock()
	w.Header().Set("Date", xp.now().UTC().Format(http.TimeFormat))
	answer := func(status int, body interface{}) {
		xp.log = append(xp.log, fmt.Sprintf("%s %s %d", r.Method, r.URL.Path, status))
		if body == nil {
			w.WriteHeader(status)
			return
		}
		jsonResponse(w, status, body)
	}
	switch r.URL.Path {
	case "/token":
		r.ParseForm()
		xp.tokenForms = append(xp.tokenForms, r.PostForm)
		proof, err := xp.takeProof(r, "")
		if err != nil {
			answer(400, map[string]string{"error": "invalid_dpop_proof", "error_description": err.Error()})
			return
		}
		switch r.PostForm.Get("grant_type") {
		case DEVICE_CODE_GRANT_TYPE:
			if xp.pendingPolls > 0 {
				xp.pendingPolls--
				xp.tokenProofs = append(xp.tokenProofs, proof)
				answer(400, map[string]string{"error": "authorization_pending"})
				return
			}
		case "refresh_token":
			if proof.Jkt != xp.boundJkt {
				answer(400, map[string]string{"error": "invalid_grant", "error_description": "The proof is by another key"})
				return
			}
		}
		xp.tokenProofs = append(xp.tokenProofs, proof)
		xp.issued++
		xp.boundJkt, xp.accessToken = proof.Jkt, fmt.Sprintf("at%d", xp.issued)
		tokenType := xp.tokenType
		if tokenType == "" {
			tokenType = "DPoP"
		}
		answer(200, map[string]interface{}{"access_token": xp.accessToken, "token_type": tokenType,
			"refresh_token": fmt.Sprintf("rt%d", xp.issued), "expires_in": 3600})
	case "/revoke":
		r.ParseForm()
		xp.revoked = append(xp.revoked, r.PostForm.Get("token"))
		xp.revocationForms = append(xp.revocationForms, r.PostForm)
		answer(200, nil)
	case "/moved":
		w.Header().Set("Location", "/landed")
		answer(http.StatusTemporaryRedirect, nil)
	default:
		accessToken := authToken(r.Header.Get("Authorization"), "DPoP")
		if accessToken == "" || accessToken != xp.accessToken {
			w.Header().Set("WWW-Authenticate", `DPoP error="invalid_token", error_description="The access token is invalid or expired", algs="ES256"`)
			answer(http.StatusUnauthorized, nil)
			return
		}
		proof, err := xp.takeProof(r, accessToken)
		if err == nil && proof.Jkt != xp.boundJkt {
			err = errors.New("the proof is by another key")
		}
		if err != nil {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`DPoP error="invalid_dpop_proof", error_description="%s", algs="ES256"`, err.Error()))
			answer(http.StatusUnauthorized, nil)
			return
		}
		body, _ := io.ReadAll(r.Body)
		xp.bodies = append(xp.bodies, r.Header.Get("Accept")+"|"+string(body))
		xp.resourceProofs = append(xp.resourceProofs, proof)
		answer(200, nil)
	}
}

// boundLogin is a login bound to the key as the token endpoint of the server would answer it, not saved yet
func (xp *dpopXp) boundLogin(key *DpopKey, accessToken string) *AccessToken {
	return &AccessToken{TokenEndpoint: xp.server.URL + "/token", AccessToken: accessToken, RefreshToken: "rt",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), TokenType: DPOP_TOKEN_TYPE, dpop: key}
}

func requestContext(t *testing.T) *cli.Context {
	set := flag.NewFlagSet("test", flag.ContinueOnError)
	set.String("cred-file", "", "")
	return cli.NewContext(cli.NewApp(), set, nil)
}

// catchExit makes the command's exit a number to look at, -1 until it exits
func catchExit(t *testing.T) *int {
	code := -1
	exit = func(c int) { code = c }
	t.Cleanup(func() { exit = os.Exit })
	return &code
}

func onOperatingSystem(t *testing.T, name string) {
	previous := operatingSystem
	operatingSystem = name
	t.Cleanup(func() { operatingSystem = previous })
}

// keychain gives the test an empty keychain that works, and one that works again afterwards
func keychain(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
}

func tokenFileOf(t *testing.T, target *remote.RemoteData) (string, map[string]interface{}) {
	t.Helper()
	path, err := tokenFile(target)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]interface{}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	return path, fields
}

func TestDpopProofIsForTheRequestAndSignedByTheKey(t *testing.T) {
	key := newTestKey(t)
	target, _ := url.Parse("HTTPS://Mgmt.Example.com:443/server:dump/a%2Fb/load?name=x#top")
	signed, err := key.Proof("POST", target, "the-access-token")
	if err != nil {
		t.Fatal(err)
	}
	proof, err := readProof(signed)
	if err != nil {
		t.Fatal(err)
	}
	if proof.Htm != "POST" || proof.Htu != "https://mgmt.example.com/server:dump/a%2Fb/load" {
		t.Errorf("proof is for %s %s", proof.Htm, proof.Htu)
	}
	if proof.Ath != athOf("the-access-token") {
		t.Errorf("ath %q is not the hash of the access token", proof.Ath)
	}
	if proof.Jkt != key.Thumbprint() {
		t.Errorf("the key of the proof has thumbprint %s, the key %s", proof.Jkt, key.Thumbprint())
	}
	if age := time.Now().Unix() - proof.Iat; age < 0 || age > 5 {
		t.Errorf("iat is %d seconds ago", age)
	}
	if id, err := base64.RawURLEncoding.DecodeString(proof.Jti); err != nil || len(id) < 16 {
		t.Errorf("jti %q is not at least 128 bits in base64url", proof.Jti)
	}

	again, err := key.Proof("POST", target, "the-access-token")
	if err != nil {
		t.Fatal(err)
	}
	if other, _ := readProof(again); other == nil || other.Jti == proof.Jti {
		t.Error("two proofs of the same request share their jti")
	}

	tokenRequest, _ := url.Parse("https://example.com/_/idprovider/system/token")
	signed, _ = key.Proof("POST", tokenRequest, "")
	if proof, err = readProof(signed); err != nil || proof.Ath != "" {
		t.Errorf("a proof without an access token has ath %v, %v", proof, err)
	}
}

func TestDpopHtu(t *testing.T) {
	for given, want := range map[string]string{
		"http://localhost:4848/api/app?x=1":   "http://localhost:4848/api/app",
		"http://LOCALHOST:80/api":             "http://localhost/api",
		"https://example.com:8443/a b":        "https://example.com:8443/a%20b",
		"https://example.com":                 "https://example.com/",
		"https://user:pw@example.com/x#y":     "https://example.com/x",
		"https://example.com/server:app/a%2F": "https://example.com/server:app/a%2F",
	} {
		u, err := url.Parse(given)
		if err != nil {
			t.Fatal(err)
		}
		if got := dpopHtu(u); got != want {
			t.Errorf("htu of %s is %s, want %s", given, got, want)
		}
	}
}

// the key and the thumbprint of the examples in RFC 9449 (figure 2 and section 6.1)
func TestDpopThumbprintOfRfc9449(t *testing.T) {
	key := &DpopKey{x: "l8tFrhx-34tV3hRICRDY9zCkDlpBhF42UQUfWVAWBFs", y: "9VE4jf_Ok_o64zbTTlcuNJajHmt6v9TDVrU0CdvGRDA"}
	if got := key.Thumbprint(); got != "0ZcOCORZNYy-DWpqq30jZyJGHTN0d2HglBV3uiguA4I" {
		t.Fatalf("thumbprint %s", got)
	}
}

func TestDpopKeyAsPem(t *testing.T) {
	key := newTestKey(t)
	text, err := key.Pem()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "-----BEGIN PRIVATE KEY-----\n") {
		t.Fatalf("not PKCS #8 in PEM: %s", text)
	}
	read, err := ParseDpopKey(text)
	if err != nil {
		t.Fatal(err)
	}
	if read.Thumbprint() != key.Thumbprint() {
		t.Fatal("another key came back")
	}
	if other := newTestKey(t); other.Thumbprint() == key.Thumbprint() {
		t.Fatal("two logins got the same key")
	}

	for name, private := range map[string]func() (interface{}, error){
		"P-384": func() (interface{}, error) { return ecdsa.GenerateKey(elliptic.P384(), rand.Reader) },
		"RSA":   func() (interface{}, error) { return rsa.GenerateKey(rand.Reader, 2048) },
	} {
		generated, err := private()
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(generated)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseDpopKey(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))); err == nil {
			t.Errorf("a %s key was taken as a DPoP key", name)
		}
	}
	if _, err := ParseDpopKey("not a key"); err == nil {
		t.Error("text that is no PEM was taken as a key")
	}
}

func TestDeviceLoginBoundToAKey(t *testing.T) {
	setupTokenTest(t, true)
	xp := newDpopXp(t)
	xp.pendingPolls = 2
	key := newTestKey(t)
	endpoints := &OAuthEndpoints{Token: xp.server.URL + "/token", Dpop: key}

	token, err := PollDeviceLogin(http.DefaultClient, endpoints, &DeviceCode{DeviceCode: "dc", ExpiresIn: 60, Interval: 0})
	if err != nil {
		t.Fatal(err)
	}
	if !token.IsDpop() || token.dpop != key || token.AccessToken != "at1" {
		t.Fatalf("unexpected login %+v", token)
	}
	// every poll is its own proof by the same key; the server refuses one it has seen
	if len(xp.tokenProofs) != 3 {
		t.Fatalf("%d proofs taken, requests:\n%s", len(xp.tokenProofs), xp.requests())
	}
	for _, proof := range xp.tokenProofs {
		if proof.Jkt != key.Thumbprint() || proof.Htm != "POST" || proof.Htu != endpoints.Token {
			t.Errorf("unexpected proof %+v", proof)
		}
	}

	// in a container, as anywhere but macOS, the key is kept with the login
	onOperatingSystem(t, "linux")
	t.Setenv(remote.CLI_REMOTE_URL, xp.server.URL)
	target := remote.GetActiveRemote()
	if err := SaveAccessToken(target, token); err != nil {
		t.Fatal(err)
	}
	_, fields := tokenFileOf(t, target)
	if fields["tokenType"] != "DPoP" || fields["dpopKeyStore"] != "file" || !strings.Contains(fmt.Sprint(fields["dpopKey"]), "BEGIN PRIVATE KEY") {
		t.Fatalf("token file %v", fields)
	}

	c := requestContext(t)
	res, err := SendRequestCustom(c, CreateRequest(c, "GET", "app/list?filter=x", nil), "", 1)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("got %v %v, requests:\n%s", res, err, xp.requests())
	}
	if len(xp.resourceProofs) != 1 || xp.resourceProofs[0].Htu != xp.server.URL+"/app/list" || xp.resourceProofs[0].Ath != athOf("at1") {
		t.Fatalf("unexpected proofs %+v", xp.resourceProofs)
	}
}

func TestBrowserLoginBoundToAKey(t *testing.T) {
	xp := newDpopXp(t)
	authorize := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"state": {q.Get("state")}, "code": {"c1"}}.Encode(), http.StatusFound)
	}))
	defer authorize.Close()
	key := newTestKey(t)
	endpoints := &OAuthEndpoints{Authorization: authorize.URL + "/authorize", Token: xp.server.URL + "/token", Dpop: key}

	login, err := StartBrowserLogin(endpoints)
	if err != nil {
		t.Fatal(err)
	}
	browse(t, login.AuthorizationUrl)
	token, err := login.Wait(http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	if !token.IsDpop() || token.dpop != key || len(xp.tokenProofs) != 1 || xp.tokenProofs[0].Jkt != key.Thumbprint() {
		t.Fatalf("unexpected login %+v, proofs %+v", token, xp.tokenProofs)
	}
}

func TestLoginTheServerDidNotBindIsNotKept(t *testing.T) {
	xp := newDpopXp(t)
	xp.tokenType = "Bearer"
	endpoints := &OAuthEndpoints{Token: xp.server.URL + "/token", Revocation: xp.server.URL + "/revoke", Dpop: newTestKey(t),
		ClientId: "registered-elsewhere"}

	token, err := PollDeviceLogin(http.DefaultClient, endpoints, &DeviceCode{DeviceCode: "dc", ExpiresIn: 60})
	if token != nil || !errors.Is(err, ErrLoginNotBound) {
		t.Fatalf("got %+v, %v", token, err)
	}
	if strings.Join(xp.revoked, ",") != "rt1" {
		t.Fatalf("the login was not ended at the server: %v", xp.revoked)
	}
	if got := xp.revocationForms[0].Get("client_id"); got != "registered-elsewhere" {
		t.Fatalf("the login was ended as client %q, not the one it was issued to", got)
	}
}

// A login bound to a key and made with a client id and an audience of the authorization server's choosing keeps
// all three: it is refreshed and ended as that client, for that audience, with a proof by its key
func TestBoundLoginKeepsItsClientIdAndAudience(t *testing.T) {
	setupTokenTest(t, true)
	onOperatingSystem(t, "linux")
	xp := newDpopXp(t)
	target := envTarget(t, "prod", "https://prod.example")
	key := newTestKey(t)
	endpoints := &OAuthEndpoints{Token: xp.server.URL + "/token", Revocation: xp.server.URL + "/revoke", Dpop: key,
		Resource: "https://prod.example", ClientId: "registered-elsewhere", Audience: "https://api.example"}

	login, err := PollDeviceLogin(http.DefaultClient, endpoints, &DeviceCode{DeviceCode: "dc", ExpiresIn: 60})
	if err != nil {
		t.Fatal(err)
	}
	if !login.IsDpop() || login.ClientId != "registered-elsewhere" || login.Audience != "https://api.example" {
		t.Fatalf("unexpected login %+v", login)
	}
	login.ExpiresAt = 0
	if err := SaveAccessToken(target, login); err != nil {
		t.Fatal(err)
	}

	if got := getAccessToken(nil, target); got != "at2" {
		t.Fatalf("the login was not refreshed: %q", got)
	}
	for i, form := range xp.tokenForms {
		if form.Get("client_id") != "registered-elsewhere" || form.Get("audience") != "https://api.example" || form.Get("resource") != "" {
			t.Fatalf("token request %d was made as %v", i, form)
		}
	}
	if len(xp.tokenForms) != 2 || len(xp.tokenProofs) != 2 || xp.tokenProofs[1].Jkt != key.Thumbprint() {
		t.Fatalf("token requests %v, proofs %+v", xp.tokenForms, xp.tokenProofs)
	}
	_, fields := tokenFileOf(t, target)
	if fields["tokenType"] != "DPoP" || fields["clientId"] != "registered-elsewhere" || fields["audience"] != "https://api.example" ||
		fields["dpopKey"] == nil {
		t.Fatalf("the refreshed login lost part of what it was made with: %v", fields)
	}

	if !RevokeLogin(http.DefaultClient, StoredAccessToken(target), nil) {
		t.Fatal("the login was not ended")
	}
	if got := xp.revocationForms[0].Get("client_id"); got != "registered-elsewhere" {
		t.Fatalf("the login was ended as client %q", got)
	}
}

func TestLoginWithoutAKeySendsNoProof(t *testing.T) {
	var proofs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proofs = append(proofs, r.Header.Get("DPoP"))
		jsonResponse(w, 200, map[string]interface{}{"access_token": "at", "token_type": "Bearer", "expires_in": 60})
	}))
	defer server.Close()

	token, err := PollDeviceLogin(http.DefaultClient, &OAuthEndpoints{Token: server.URL + "/token"}, &DeviceCode{DeviceCode: "dc", ExpiresIn: 60})
	if err != nil || token.IsDpop() || token.authorization() != "Bearer at" {
		t.Fatalf("got %+v, %v", token, err)
	}
	if strings.Join(proofs, ",") != "" {
		t.Fatalf("a proof was sent: %v", proofs)
	}
}

func TestRefusedTokenOfABoundLoginIsRefreshedWithAProof(t *testing.T) {
	setupTokenTest(t, true)
	onOperatingSystem(t, "linux")
	xp := newDpopXp(t)
	key := newTestKey(t)
	xp.bind(key, "another")
	t.Setenv(remote.CLI_REMOTE_URL, xp.server.URL)
	target := remote.GetActiveRemote()
	if err := SaveAccessToken(target, xp.boundLogin(key, "stale")); err != nil {
		t.Fatal(err)
	}

	c := requestContext(t)
	req := CreateRequest(c, "POST", "app/install", strings.NewReader("payload"))
	req.Header.Set("Accept", "text/event-stream")
	if req.Header.Get("Authorization") != "DPoP stale" || req.Header.Get("DPoP") != "" {
		t.Fatalf("unexpected request headers %v", req.Header)
	}
	res, err := SendRequestCustom(c, req, "", 1)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("got %v %v, requests:\n%s", res, err, xp.requests())
	}
	if got, want := xp.requests(), "POST /app/install 401\nPOST /token 200\nPOST /app/install 200"; got != want {
		t.Fatalf("requests:\n%s", got)
	}
	if strings.Join(xp.bodies, ",") != "text/event-stream|payload" {
		t.Fatalf("the retry lost its header or body: %v", xp.bodies)
	}
	if xp.tokenProofs[0].Ath != "" || xp.resourceProofs[0].Ath != athOf("at1") {
		t.Fatalf("unexpected proofs %+v %+v", xp.tokenProofs[0], xp.resourceProofs[0])
	}

	// the refreshed login is still bound to its key
	_, fields := tokenFileOf(t, target)
	if fields["accessToken"] != "at1" || fields["tokenType"] != "DPoP" || fields["dpopKeyStore"] != "file" || fields["dpopKey"] == nil {
		t.Fatalf("token file %v", fields)
	}
	if login := activeLogin(c, target); login == nil || login.dpop.Thumbprint() != key.Thumbprint() {
		t.Fatalf("the key of the login changed: %+v", login)
	}
}

func TestRefreshByAnotherKeyEndsTheLogin(t *testing.T) {
	setupTokenTest(t, true)
	onOperatingSystem(t, "linux")
	xp := newDpopXp(t)
	xp.bind(newTestKey(t), "at")
	target := envTarget(t, "prod", "https://prod.example")
	login := xp.boundLogin(newTestKey(t), "stale")
	login.ExpiresAt = 0
	if err := SaveAccessToken(target, login); err != nil {
		t.Fatal(err)
	}

	if got := getAccessToken(nil, target); got != "" {
		t.Fatalf("got the access token %q", got)
	}
	if HasAccessToken(target) {
		t.Fatal("a login the server refused for its key is still kept")
	}
}

func TestProofIsSignedAgainByTheServersClock(t *testing.T) {
	setupTokenTest(t, true)
	onOperatingSystem(t, "linux")
	xp := newDpopXp(t)
	xp.clockOffset = 10 * time.Minute
	key := newTestKey(t)
	xp.bind(key, "at")
	t.Setenv(remote.CLI_REMOTE_URL, xp.server.URL)
	target := remote.GetActiveRemote()
	if err := SaveAccessToken(target, xp.boundLogin(key, "at")); err != nil {
		t.Fatal(err)
	}
	exitCode := catchExit(t)

	c := requestContext(t)
	res, err := SendRequestCustom(c, CreateRequest(c, "POST", "repo/create", strings.NewReader("payload")), "", 1)
	if err != nil || res.StatusCode != 200 || *exitCode != -1 {
		t.Fatalf("got %v %v, exit %d, requests:\n%s", res, err, *exitCode, xp.requests())
	}
	if got, want := xp.requests(), "POST /repo/create 401\nPOST /repo/create 200"; got != want {
		t.Fatalf("requests:\n%s", got)
	}
	if strings.Join(xp.bodies, ",") != "|payload" {
		t.Fatalf("the retry lost its body: %v", xp.bodies)
	}
	if offset := time.Duration(dpopClockOffset.Load()); offset < 9*time.Minute || offset > 11*time.Minute {
		t.Fatalf("clock offset %v", offset)
	}

	// the offset stays for the rest of the command: the next request is taken at once, and so is a refresh
	if res, err = SendRequestCustom(c, CreateRequest(c, "GET", "repo/list", nil), "", 1); err != nil || res.StatusCode != 200 {
		t.Fatalf("got %v %v", res, err)
	}
	if _, err := refreshAccessToken(http.DefaultClient, xp.boundLogin(key, "at")); err != nil {
		t.Fatal(err)
	}
	if got, want := xp.requests(), "POST /repo/create 401\nPOST /repo/create 200\nGET /repo/list 200\nPOST /token 200"; got != want {
		t.Fatalf("requests:\n%s", got)
	}
}

func TestTokenRequestIsSignedAgainByTheServersClock(t *testing.T) {
	xp := newDpopXp(t)
	xp.clockOffset = -10 * time.Minute
	key := newTestKey(t)
	xp.bind(key, "at")

	refreshed, err := refreshAccessToken(http.DefaultClient, xp.boundLogin(key, "at"))
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.AccessToken != "at1" || !refreshed.IsDpop() || refreshed.dpop != key {
		t.Fatalf("unexpected login %+v", refreshed)
	}
	if got, want := xp.requests(), "POST /token 400\nPOST /token 200"; got != want {
		t.Fatalf("requests:\n%s", got)
	}
}

func TestRefusedProofKeepsTheLogin(t *testing.T) {
	setupTokenTest(t, true)
	onOperatingSystem(t, "linux")
	xp := newDpopXp(t)
	xp.refuseProofs = true
	key := newTestKey(t)
	xp.bind(key, "at")
	t.Setenv(remote.CLI_REMOTE_URL, xp.server.URL)
	target := remote.GetActiveRemote()
	if err := SaveAccessToken(target, xp.boundLogin(key, "at")); err != nil {
		t.Fatal(err)
	}
	exitCode := catchExit(t)

	c := requestContext(t)
	if _, err := SendRequestCustom(c, CreateRequest(c, "GET", "repo/list", nil), "", 1); err == nil || *exitCode != 1 {
		t.Fatalf("err %v, exit %d", err, *exitCode)
	}
	// once more by the server's clock, then no further: neither a third try nor a refresh
	if got, want := xp.requests(), "GET /repo/list 401\nGET /repo/list 401"; got != want {
		t.Fatalf("requests:\n%s", got)
	}
	if login := StoredAccessToken(target); login == nil || login.AccessToken != "at" || login.DpopKey == "" {
		t.Fatalf("the login was not kept: %+v", login)
	}

	// a refresh whose proof is refused keeps the login as well
	*exitCode = -1
	if got := forceRefreshAccessToken(c, target); got != "" || *exitCode != 1 || !HasAccessToken(target) {
		t.Fatalf("got %q, exit %d, login kept: %v", got, *exitCode, HasAccessToken(target))
	}
}

func TestEveryRedirectHopGetsItsOwnProof(t *testing.T) {
	setupTokenTest(t, true)
	onOperatingSystem(t, "linux")
	xp := newDpopXp(t)
	key := newTestKey(t)
	xp.bind(key, "at")
	t.Setenv(remote.CLI_REMOTE_URL, xp.server.URL)
	if err := SaveAccessToken(remote.GetActiveRemote(), xp.boundLogin(key, "at")); err != nil {
		t.Fatal(err)
	}

	c := requestContext(t)
	res, err := SendRequestCustom(c, CreateRequest(c, "GET", "moved", nil), "", 1)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("got %v %v, requests:\n%s", res, err, xp.requests())
	}
	if len(xp.resourceProofs) != 1 || xp.resourceProofs[0].Htu != xp.server.URL+"/landed" {
		t.Fatalf("unexpected proofs %+v", xp.resourceProofs)
	}
}

// keychainIdOf is what the key of the target's login is filed under in the keychain, as its token file says
func keychainIdOf(t *testing.T, target *remote.RemoteData) string {
	t.Helper()
	_, fields := tokenFileOf(t, target)
	id, _ := fields["dpopKeyId"].(string)
	return id
}

// inKeychain is the thumbprint of the key filed under the id in the keychain, or empty string if there is none
func inKeychain(t *testing.T, id string) string {
	t.Helper()
	kept, err := keyring.Get("enonic-cli-dpop", id)
	if errors.Is(err, keyring.ErrNotFound) {
		return ""
	} else if err != nil {
		t.Fatal(err)
	}
	key, err := ParseDpopKey(kept)
	if err != nil {
		t.Fatal(err)
	}
	return key.Thumbprint()
}

func TestKeyIsKeptInTheKeychainOnMacOs(t *testing.T) {
	setupTokenTest(t, true)
	keychain(t)
	onOperatingSystem(t, "darwin")
	xp := newDpopXp(t)
	key := newTestKey(t)
	target := envTarget(t, "prod", "https://prod.example")
	if err := SaveAccessToken(target, xp.boundLogin(key, "at")); err != nil {
		t.Fatal(err)
	}

	_, fields := tokenFileOf(t, target)
	if fields["tokenType"] != "DPoP" || fields["dpopKeyStore"] != "keychain" || fields["dpopKey"] != nil {
		t.Fatalf("token file %v", fields)
	}
	id := keychainIdOf(t, target)
	if !strings.HasPrefix(id, "prod.") || len(id) != len("prod.")+16 {
		t.Fatalf("the key is filed under %q", id)
	}
	if inKeychain(t, id) != key.Thumbprint() {
		t.Fatal("the keychain does not hold the key of the login")
	}
	if login := activeLogin(nil, target); login == nil || login.dpop.Thumbprint() != key.Thumbprint() {
		t.Fatalf("the login came back without its key: %+v", login)
	}

	if removed, err := RemoveAccessToken(target); !removed || err != nil {
		t.Fatalf("removed %v, %v", removed, err)
	}
	if inKeychain(t, id) != "" {
		t.Fatal("the key outlived its login")
	}
}

func TestLoginsOfTheSameNameInDifferentHomesKeepTheirOwnKeys(t *testing.T) {
	setupTokenTest(t, true)
	keychain(t)
	onOperatingSystem(t, "darwin")
	xp := newDpopXp(t)
	target := envTarget(t, "prod", "https://prod.example")
	homeA, homeB := t.TempDir(), t.TempDir()
	keyA, keyB := newTestKey(t), newTestKey(t)
	keyOfLoginIn := func(home string) string {
		t.Setenv("ENONIC_CLI_HOME_PATH", home)
		login := activeLogin(nil, target)
		if login == nil {
			t.Fatalf("no login in %s", home)
		}
		return login.dpop.Thumbprint()
	}

	t.Setenv("ENONIC_CLI_HOME_PATH", homeA)
	if err := SaveAccessToken(target, xp.boundLogin(keyA, "at")); err != nil {
		t.Fatal(err)
	}
	idA := keychainIdOf(t, target)
	t.Setenv("ENONIC_CLI_HOME_PATH", homeB)
	if err := SaveAccessToken(target, xp.boundLogin(keyB, "at")); err != nil {
		t.Fatal(err)
	}
	idB := keychainIdOf(t, target)

	if idA == idB {
		t.Fatalf("both logins file their key under %q", idA)
	}
	if keyOfLoginIn(homeA) != keyA.Thumbprint() || keyOfLoginIn(homeB) != keyB.Thumbprint() {
		t.Fatal("a login came back with the key of the other")
	}

	t.Setenv("ENONIC_CLI_HOME_PATH", homeA)
	if removed, err := RemoveAccessToken(target); !removed || err != nil {
		t.Fatalf("removed %v, %v", removed, err)
	}
	if inKeychain(t, idA) != "" {
		t.Fatal("the key outlived its login")
	}
	if keyOfLoginIn(homeB) != keyB.Thumbprint() {
		t.Fatal("removing one login took the key of the other")
	}
}

func TestSaveThatFailsLeavesTheLoginInPlaceWithItsKey(t *testing.T) {
	setupTokenTest(t, true)
	keychain(t)
	onOperatingSystem(t, "darwin")
	xp := newDpopXp(t)
	target := envTarget(t, "prod", "https://prod.example")
	kept := newTestKey(t)
	if err := SaveAccessToken(target, xp.boundLogin(kept, "at")); err != nil {
		t.Fatal(err)
	}
	keptId := keychainIdOf(t, target)

	// the token file cannot be written, e.g. on a full disk; what would have been written is looked at
	var unwritten []string
	write := writeFileAtomic
	writeFileAtomic = func(_ string, data []byte, _ os.FileMode) error {
		var fields map[string]interface{}
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		id, _ := fields["dpopKeyId"].(string)
		unwritten = append(unwritten, id)
		return errors.New("no space left on device")
	}
	t.Cleanup(func() { writeFileAtomic = write })

	// a login with a key of its own in the keychain, and a login without a key
	if err := SaveAccessToken(target, xp.boundLogin(newTestKey(t), "at2")); err == nil {
		t.Fatal("a login that was not written was taken as saved")
	}
	if err := SaveAccessToken(target, validToken("bearer")); err == nil {
		t.Fatal("a login that was not written was taken as saved")
	}
	writeFileAtomic = write

	if len(unwritten) != 2 || unwritten[0] == "" || unwritten[0] == keptId {
		t.Fatalf("the logins that were not written filed their keys under %q", unwritten)
	}
	if inKeychain(t, unwritten[0]) != "" {
		t.Fatal("the key of a login that was not saved was left in the keychain")
	}
	if keychainIdOf(t, target) != keptId || inKeychain(t, keptId) != kept.Thumbprint() {
		t.Fatal("the login in place lost its key")
	}
	if login := activeLogin(nil, target); login == nil || login.AccessToken != "at" || login.dpop.Thumbprint() != kept.Thumbprint() {
		t.Fatalf("the login in place is not usable any more: %+v", login)
	}
}

func TestKeyIsKeptInTheFileWhenTheKeychainFails(t *testing.T) {
	setupTokenTest(t, true)
	keyring.MockInitWithError(errors.New("keychain is locked"))
	t.Cleanup(keyring.MockInit)
	onOperatingSystem(t, "darwin")
	if err := CheckDpopKeyStore(); err != nil {
		t.Fatalf("the login was not started although the file takes the key: %v", err)
	}
	xp := newDpopXp(t)
	key := newTestKey(t)
	target := envTarget(t, "prod", "https://prod.example")
	if err := SaveAccessToken(target, xp.boundLogin(key, "at")); err != nil {
		t.Fatal(err)
	}
	_, fields := tokenFileOf(t, target)
	if fields["dpopKeyStore"] != "file" || fields["dpopKey"] == nil {
		t.Fatalf("token file %v", fields)
	}
	if login := activeLogin(nil, target); login == nil || login.dpop.Thumbprint() != key.Thumbprint() {
		t.Fatalf("the login came back without its key: %+v", login)
	}
}

func TestKeyStoreNamedInTheEnvironment(t *testing.T) {
	setupTokenTest(t, true)
	xp := newDpopXp(t)
	target := envTarget(t, "prod", "https://prod.example")

	// the keychain where it is not the default
	keychain(t)
	onOperatingSystem(t, "linux")
	t.Setenv(DPOP_KEY_STORE_ENV_VAR, "Keychain")
	if err := SaveAccessToken(target, xp.boundLogin(newTestKey(t), "at")); err != nil {
		t.Fatal(err)
	}
	if _, fields := tokenFileOf(t, target); fields["dpopKeyStore"] != "keychain" || fields["dpopKey"] != nil {
		t.Fatalf("token file %v", fields)
	}
	RemoveAccessToken(target)

	if err := CheckDpopKeyStore(); err != nil {
		t.Fatalf("a keychain that works was refused: %v", err)
	}

	// a keychain that was asked for and fails is an error: the key goes nowhere else, and the login is not started
	keyring.MockInitWithError(errors.New("no keychain here"))
	if err := CheckDpopKeyStore(); err == nil || !strings.Contains(err.Error(), "no keychain here") {
		t.Fatalf("a keychain that fails was taken: %v", err)
	}
	err := SaveAccessToken(target, xp.boundLogin(newTestKey(t), "at"))
	if err == nil || !strings.Contains(err.Error(), "no keychain here") || HasAccessToken(target) {
		t.Fatalf("err %v, login kept: %v", err, HasAccessToken(target))
	}

	// the file where the keychain is the default
	keyring.MockInit()
	onOperatingSystem(t, "darwin")
	t.Setenv(DPOP_KEY_STORE_ENV_VAR, "file")
	if err := CheckDpopKeyStore(); err != nil {
		t.Fatal(err)
	}
	if err := SaveAccessToken(target, xp.boundLogin(newTestKey(t), "at")); err != nil {
		t.Fatal(err)
	}
	if _, fields := tokenFileOf(t, target); fields["dpopKeyStore"] != "file" || fields["dpopKey"] == nil {
		t.Fatalf("token file %v", fields)
	}
	if id := keychainIdOf(t, target); id != "" {
		t.Fatalf("the key went to the keychain as well, under %q", id)
	}

	t.Setenv(DPOP_KEY_STORE_ENV_VAR, "vault")
	if err := CheckDpopKeyStore(); err == nil || !strings.Contains(err.Error(), DPOP_KEY_STORE_ENV_VAR) {
		t.Fatalf("an unknown store was taken: %v", err)
	}
	if err := SaveAccessToken(target, xp.boundLogin(newTestKey(t), "at")); err == nil {
		t.Fatal("a login was saved with its key in an unknown store")
	}
}

func TestKeyInTheKeychainGoesWithTheLoginItBelongsTo(t *testing.T) {
	setupTokenTest(t, true)
	keychain(t)
	onOperatingSystem(t, "darwin")
	xp := newDpopXp(t)
	target := envTarget(t, "prod", "https://prod.example")

	// a login that takes the place of another has its own key there, and the key it replaces goes
	first, second := newTestKey(t), newTestKey(t)
	if err := SaveAccessToken(target, xp.boundLogin(first, "at")); err != nil {
		t.Fatal(err)
	}
	firstId := keychainIdOf(t, target)
	if err := SaveAccessToken(target, xp.boundLogin(second, "at")); err != nil {
		t.Fatal(err)
	}
	secondId := keychainIdOf(t, target)
	if secondId == firstId || inKeychain(t, secondId) != second.Thumbprint() {
		t.Fatal("the keychain does not hold the key of the login that is kept")
	}
	if inKeychain(t, firstId) != "" {
		t.Fatal("the key outlived the login it was replaced by")
	}

	// a login without a key leaves none behind
	if err := SaveAccessToken(target, validToken("bearer")); err != nil {
		t.Fatal(err)
	}
	if inKeychain(t, secondId) != "" {
		t.Fatal("the key outlived the login it was replaced by")
	}

	// neither does a login the server no longer takes
	xp.bind(newTestKey(t), "at")
	third := xp.boundLogin(newTestKey(t), "stale")
	third.ExpiresAt = 0
	if err := SaveAccessToken(target, third); err != nil {
		t.Fatal(err)
	}
	thirdId := keychainIdOf(t, target)
	if got := getAccessToken(nil, target); got != "" || HasAccessToken(target) || inKeychain(t, thirdId) != "" {
		t.Fatalf("token %q, login kept: %v, key kept: %v", got, HasAccessToken(target), inKeychain(t, thirdId) != "")
	}
}

func TestLoginWhoseKeyIsGoneSaysSo(t *testing.T) {
	setupTokenTest(t, true)
	keychain(t)
	onOperatingSystem(t, "darwin")
	xp := newDpopXp(t)
	target := envTarget(t, "prod", "https://prod.example")
	if err := SaveAccessToken(target, xp.boundLogin(newTestKey(t), "at")); err != nil {
		t.Fatal(err)
	}
	if err := keyring.Delete("enonic-cli-dpop", keychainIdOf(t, target)); err != nil {
		t.Fatal(err)
	}
	exitCode := catchExit(t)

	if got := getAccessToken(nil, target); got != "" || *exitCode != 1 {
		t.Fatalf("token %q, exit %d", got, *exitCode)
	}
	if !HasAccessToken(target) {
		t.Fatal("the login was removed, though it may only be the keychain that cannot be read now")
	}
}

func TestScopeHintForABoundLoginAsksForABoundLogin(t *testing.T) {
	setupTokenTest(t, true)
	onOperatingSystem(t, "linux")
	xp := newDpopXp(t)
	target := envTarget(t, "prod", "https://prod.example")
	target.Source = remote.SOURCE_FLAG
	if err := SaveAccessToken(target, xp.boundLogin(newTestKey(t), "at")); err != nil {
		t.Fatal(err)
	}
	if got := loginWithScopeHint(target, "cms.read", "app.read"); got != `enonic login --env prod --dpop --add-scope "app.read"` {
		t.Errorf("unexpected hint %q", got)
	}
}

func TestChallengesOfABoundLogin(t *testing.T) {
	forbidden := &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}}
	forbidden.Header.Add("WWW-Authenticate", `DPoP error="insufficient_scope", scope="app.read", algs="ES256"`)
	if got := MissingScope(forbidden); got != "app.read" {
		t.Errorf("missing scope %q", got)
	}

	refused := &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}}
	refused.Header.Add("WWW-Authenticate", `Bearer resource_metadata="https://x.example/meta", DPoP error="invalid_dpop_proof", error_description="iat is too old", algs="ES256"`)
	if description, ok := dpopProofRefused(refused); !ok || description != "iat is too old" {
		t.Errorf("got %q, %v", description, ok)
	}

	expired := &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}}
	expired.Header.Add("WWW-Authenticate", `DPoP error="invalid_token", algs="ES256"`)
	if _, ok := dpopProofRefused(expired); ok {
		t.Error("a refused token was taken for a refused proof")
	}
	bearer := &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}}
	bearer.Header.Add("WWW-Authenticate", `Bearer error="invalid_dpop_proof"`)
	if _, ok := dpopProofRefused(bearer); ok {
		t.Error("a Bearer challenge was taken for a refused proof")
	}
}

func TestAuthorizationSchemes(t *testing.T) {
	for header, want := range map[string]string{"DPoP abc": "abc", "dpop abc": "abc", "DPoP  abc ": "abc", "Bearer abc": "", "DPoP": "", "DPoPabc": ""} {
		if got := authToken(header, "DPoP"); got != want {
			t.Errorf("token of %q is %q, want %q", header, got, want)
		}
	}
	if !isLoginAuthorization("Bearer x") || !isLoginAuthorization("DPoP x") || isLoginAuthorization("Basic x") || isLoginAuthorization("") {
		t.Error("unexpected schemes taken for a login")
	}
}

func TestDiscoveryTellsWhetherDpopIsOffered(t *testing.T) {
	for _, algs := range [][]string{nil, {"RS256"}, {"RS256", "ES256"}} {
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			metadata := map[string]interface{}{"issuer": server.URL, "device_authorization_endpoint": server.URL + "/device/code",
				"token_endpoint": server.URL + "/token"}
			if algs != nil {
				metadata["dpop_signing_alg_values_supported"] = algs
			}
			jsonResponse(w, 200, metadata)
		}))
		mgmtUrl, _ := url.Parse("https://mgmt.example")
		endpoints, err := DiscoverIssuerEndpoints(http.DefaultClient, server.URL, mgmtUrl)
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		if want := len(algs) == 2; endpoints.OffersDpop() != want {
			t.Errorf("offered with %v: %v", algs, endpoints.OffersDpop())
		}
	}
}
