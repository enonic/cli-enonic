package common

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// DPOP_TOKEN_TYPE is the token_type of an access token bound to a key (RFC 9449), and the Authorization scheme
// it is sent with
const DPOP_TOKEN_TYPE = "DPoP"

// DPOP_ALG is the algorithm the CLI signs proofs with
const DPOP_ALG = "ES256"

const dpopProofType = "dpop+jwt"

const dpopKeyPemType = "PRIVATE KEY"

const invalidDpopProof = "invalid_dpop_proof"

// DpopKey is the key a login is bound to: the access token and the refresh token of the login are only good
// together with a proof signed by it. Each login gets its own
type DpopKey struct {
	private *ecdsa.PrivateKey
	x, y    string
}

// NewDpopKey generates the key of a new login
func NewDpopKey() (*DpopKey, error) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return newDpopKey(private)
}

func newDpopKey(private *ecdsa.PrivateKey) (*DpopKey, error) {
	if private.Curve != elliptic.P256() {
		return nil, errors.New("the DPoP key is not a P-256 key")
	}
	public, err := private.PublicKey.ECDH()
	if err != nil {
		return nil, err
	}
	// the uncompressed point: 0x04, then X and Y as 32 bytes each
	point := public.Bytes()
	return &DpopKey{
		private: private,
		x:       base64.RawURLEncoding.EncodeToString(point[1:33]),
		y:       base64.RawURLEncoding.EncodeToString(point[33:65]),
	}, nil
}

// ParseDpopKey reads a key from the PEM that Pem gives
func ParseDpopKey(text string) (*DpopKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil || block.Type != dpopKeyPemType {
		return nil, errors.New("not a PEM private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	private, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("the DPoP key is not an EC key")
	}
	return newDpopKey(private)
}

// Pem is the private key as PKCS #8 in PEM
func (k *DpopKey) Pem() (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k.private)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: dpopKeyPemType, Bytes: der})), nil
}

// Jwk is the public key as it goes in the header of a proof
func (k *DpopKey) Jwk() map[string]string {
	return map[string]string{"kty": "EC", "crv": "P-256", "x": k.x, "y": k.y}
}

// Thumbprint is the JWK SHA-256 thumbprint of the public key (RFC 7638), which the server keeps with the login
// and puts in the access token as cnf.jkt
func (k *DpopKey) Thumbprint() string {
	// the required members in lexicographic order, without whitespace
	sum := sha256.Sum256([]byte(fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, k.x, k.y)))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Proof signs a proof for one request (RFC 9449 section 4.2): the method, the URL without query and fragment,
// the time and an id that makes it good only once. A request that carries an access token names it by its hash
func (k *DpopKey) Proof(method string, target *url.URL, accessToken string) (string, error) {
	id := make([]byte, 20)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	claims := jwt.MapClaims{
		"jti": base64.RawURLEncoding.EncodeToString(id),
		"htm": method,
		"htu": dpopHtu(target),
		"iat": dpopNow().Unix(),
	}
	if accessToken != "" {
		sum := sha256.Sum256([]byte(accessToken))
		claims["ath"] = base64.RawURLEncoding.EncodeToString(sum[:])
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header["typ"] = dpopProofType
	token.Header["jwk"] = k.Jwk()
	return token.SignedString(k.private)
}

// dpopHtu is the URL a proof names: lower case scheme and host, no default port, the path as it is sent, "/" for
// none, and neither query nor fragment
func dpopHtu(target *url.URL) string {
	scheme := strings.ToLower(target.Scheme)
	host := strings.ToLower(target.Host)
	if port := target.Port(); (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		host = strings.TrimSuffix(host, ":"+port)
	}
	path := target.EscapedPath()
	if path == "" {
		path = "/"
	}
	return scheme + "://" + host + path
}

// dpopClockOffset is how far the server's clock is from this machine's, in nanoseconds, once a proof was
// refused and the server's Date told. A proof is good for about a minute around the server's time, and a clock
// in a container or a VM can be further off than that
var dpopClockOffset atomic.Int64

func dpopNow() time.Time {
	return time.Now().Add(time.Duration(dpopClockOffset.Load()))
}

// correctDpopClock sets the clock offset from the Date of a response that refused a proof, and reports whether
// the response had one
func correctDpopClock(res *http.Response) bool {
	server, err := http.ParseTime(res.Header.Get("Date"))
	if err != nil {
		return false
	}
	dpopClockOffset.Store(int64(time.Until(server)))
	return true
}

// dpopKeyContext carries the key of the login a request is made with
type dpopKeyContext struct{}

// dpopClockCorrectedContext marks a request sent again after the clock offset was set, so it is not sent a
// third time
type dpopClockCorrectedContext struct{}

// withDpopKey makes the request one that is sent with a proof signed by the key
func withDpopKey(req *http.Request, key *DpopKey) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), dpopKeyContext{}, key))
}

func dpopKeyOf(req *http.Request) *DpopKey {
	key, _ := req.Context().Value(dpopKeyContext{}).(*DpopKey)
	return key
}

// dpopTransport signs a proof for every request made with a DPoP key as it is sent, so the first try, a retry
// and every redirect hop get their own proof for their own method and URL
type dpopTransport struct {
	base http.RoundTripper
}

func (t *dpopTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	key := dpopKeyOf(req)
	if key == nil {
		return base.RoundTrip(req)
	}
	proof, err := key.Proof(req.Method, req.URL, authToken(req.Header.Get("Authorization"), DPOP_TOKEN_TYPE))
	if err != nil {
		return nil, fmt.Errorf("could not sign the DPoP proof: %v", err)
	}
	// a RoundTripper must leave the request as it is
	signed := req.Clone(req.Context())
	signed.Header.Set("DPoP", proof)
	res, err := base.RoundTrip(signed)
	if res != nil {
		res.Request = req
	}
	return res, err
}

// withDpopTransport is the client with proofs signed for the requests that carry a DPoP key
func withDpopTransport(client *http.Client) *http.Client {
	if _, wrapped := client.Transport.(*dpopTransport); wrapped {
		return client
	}
	signing := *client
	signing.Transport = &dpopTransport{base: client.Transport}
	return &signing
}

// authToken is the credentials of an Authorization header value of the scheme, or empty string for another
// scheme. A scheme is not case sensitive (RFC 9110 section 11.1)
func authToken(header, scheme string) string {
	if len(header) <= len(scheme) || header[len(scheme)] != ' ' || !strings.EqualFold(header[:len(scheme)], scheme) {
		return ""
	}
	return strings.TrimSpace(header[len(scheme)+1:])
}

// isLoginAuthorization tells whether the Authorization header value carries an access token, bound or not
func isLoginAuthorization(header string) bool {
	return authToken(header, "Bearer") != "" || authToken(header, DPOP_TOKEN_TYPE) != ""
}

// dpopProofRefused is the server's description when the response refuses the proof of the request and not its
// access token: 401 with a DPoP challenge of error="invalid_dpop_proof" (RFC 9449 section 7.1)
func dpopProofRefused(res *http.Response) (string, bool) {
	if res.StatusCode != http.StatusUnauthorized {
		return "", false
	}
	for _, header := range res.Header.Values("WWW-Authenticate") {
		if params, ok := challengeParams(header, DPOP_TOKEN_TYPE); ok && params["error"] == invalidDpopProof {
			return params["error_description"], true
		}
	}
	return "", false
}
