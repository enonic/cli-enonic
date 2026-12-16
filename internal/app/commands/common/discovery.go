package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrNoDiscovery means the management endpoint does not say where a token for it is issued, e.g. XP
// older than 8.2, or a management endpoint without OAuth discovery
var ErrNoDiscovery = errors.New("the management endpoint does not serve OAuth discovery")

type protectedResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
}

type authorizationServerMetadata struct {
	Issuer                      string `json:"issuer"`
	AuthorizationEndpoint       string `json:"authorization_endpoint"`
	DeviceAuthorizationEndpoint string `json:"device_authorization_endpoint"`
	TokenEndpoint               string `json:"token_endpoint"`
	RevocationEndpoint          string `json:"revocation_endpoint"`
	// the algorithms DPoP proofs are taken in (RFC 9449 section 5.1), absent without DPoP
	DpopSigningAlgValuesSupported []string `json:"dpop_signing_alg_values_supported"`
}

// DiscoverEndpoints finds where to log in for the management endpoint: the Bearer challenge of an
// unauthenticated request names its protected resource metadata (RFC 9728 section 5.1), which names the
// authorization server, whose metadata (RFC 8414 or OpenID Connect Discovery) gives the device
// authorization and token endpoints. The token is asked for the management endpoint itself (RFC 8707).
// The well-known location is not tried: XP always answers with the challenge, so an endpoint that does
// not is the problem to report
func DiscoverEndpoints(client *http.Client, mgmtUrl *url.URL) (*OAuthEndpoints, error) {
	resource := mgmtKey(mgmtUrl)

	metadataUrl, err := resourceMetadataFromChallenge(client, resource)
	if err != nil {
		return nil, err
	}
	var prm protectedResourceMetadata
	found, err := getJson(client, metadataUrl, &prm)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("protected resource metadata %s, named by the challenge, is not served", metadataUrl)
	}
	if prm.Resource != resource {
		return nil, fmt.Errorf("protected resource metadata is for %q, not %q", prm.Resource, resource)
	}
	if len(prm.AuthorizationServers) == 0 {
		return nil, fmt.Errorf("protected resource metadata %s names no authorization server", metadataUrl)
	}

	return DiscoverIssuerEndpoints(client, prm.AuthorizationServers[0], mgmtUrl)
}

// DiscoverIssuerEndpoints reads the device authorization and token endpoints from the authorization
// server's metadata, for a token asked for the management endpoint
func DiscoverIssuerEndpoints(client *http.Client, issuer string, mgmtUrl *url.URL) (*OAuthEndpoints, error) {
	issuerUrl, err := url.Parse(issuer)
	if err != nil || issuerUrl.Host == "" {
		return nil, fmt.Errorf("invalid authorization server %q", issuer)
	}
	asm, err := authorizationServerMetadataOf(client, issuerUrl)
	if err != nil {
		return nil, err
	}
	if asm.Issuer != issuer {
		return nil, fmt.Errorf("authorization server metadata is for %q, not %q", asm.Issuer, issuer)
	}
	if (asm.DeviceAuthorizationEndpoint == "" && asm.AuthorizationEndpoint == "") || asm.TokenEndpoint == "" {
		return nil, fmt.Errorf("authorization server %s does not offer device or browser login", issuer)
	}
	revocation := asm.RevocationEndpoint
	if revocation == "" {
		revocation = xpRevocationEndpoint(issuer, asm.TokenEndpoint)
	}
	return &OAuthEndpoints{
		Authorization:       asm.AuthorizationEndpoint,
		DeviceAuthorization: asm.DeviceAuthorizationEndpoint,
		Token:               asm.TokenEndpoint,
		Revocation:          revocation,
		Resource:            mgmtKey(mgmtUrl),
		DpopAlgs:            asm.DpopSigningAlgValuesSupported,
		ClientId:            cliClientId(),
		Audience:            cliAudience(),
	}, nil
}

// xpRevocationEndpoint is XP's revocation endpoint for an XP id provider whose metadata names none: XP serves
// it beside the token endpoint and leaves it out of metadata read over plain http (RFC 7009). Empty for any
// other authorization server
func xpRevocationEndpoint(issuer, tokenEndpoint string) string {
	if !strings.Contains(issuer, "/_/idprovider/") || tokenEndpoint != issuer+"/token" {
		return ""
	}
	return issuer + "/revoke"
}

// authorizationServerMetadataOf tries the locations MCP clients try, in their order: OAuth metadata, then
// OpenID Connect Discovery with the well-known suffix inserted before the path and appended to it
func authorizationServerMetadataOf(client *http.Client, issuer *url.URL) (*authorizationServerMetadata, error) {
	locations := []string{wellKnownUrl(issuer, "oauth-authorization-server"), wellKnownUrl(issuer, "openid-configuration")}
	if path := strings.TrimRight(issuer.Path, "/"); path != "" {
		locations = append(locations, fmt.Sprintf("%s://%s%s/.well-known/openid-configuration", issuer.Scheme, issuer.Host, path))
	}
	for _, location := range locations {
		var asm authorizationServerMetadata
		found, err := getJson(client, location, &asm)
		if err != nil {
			return nil, err
		}
		if found {
			return &asm, nil
		}
	}
	return nil, fmt.Errorf("authorization server %s serves no metadata", issuer.String())
}

// resourceMetadataFromChallenge is the protected resource metadata URL in the Bearer challenge of an
// unauthenticated request to the resource (RFC 9728 section 5.1). Without one, the error says what came back
func resourceMetadataFromChallenge(client *http.Client, resource string) (string, error) {
	// XP names the resource after the path requested, so request the resource itself; the root as "/"
	probe := resource
	if u, err := url.Parse(resource); err == nil && u.Path == "" {
		probe += "/"
	}
	res, err := client.Get(probe)
	if err != nil {
		return "", fmt.Errorf("cannot reach %s: %w", probe, err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		return "", fmt.Errorf("%w: %s answered %s to a request without a token, not 401", ErrNoDiscovery, probe, res.Status)
	}
	challenges := res.Header.Values("WWW-Authenticate")
	for _, header := range challenges {
		if params, ok := bearerChallengeParams(header); ok && params["resource_metadata"] != "" {
			return params["resource_metadata"], nil
		}
	}
	if len(challenges) == 0 {
		return "", fmt.Errorf("%w: %s answered 401 without a WWW-Authenticate challenge", ErrNoDiscovery, probe)
	}
	return "", fmt.Errorf("%w: %s answered 401 without a Bearer resource_metadata, challenges: %s", ErrNoDiscovery, probe,
		strings.Join(challenges, "; "))
}

// bearerChallengeParams reads the auth-params of the Bearer challenge in a WWW-Authenticate header value,
// which can hold several challenges
func bearerChallengeParams(header string) (map[string]string, bool) {
	return challengeParams(header, "Bearer")
}

// challengeParams reads the auth-params of the challenge of the scheme in a WWW-Authenticate header value,
// which can hold several challenges
func challengeParams(header, scheme string) (map[string]string, bool) {
	var params map[string]string
	rest := header
	for rest != "" {
		rest = strings.TrimLeft(rest, " ,")
		name, value, next, isParam := nextAuthItem(rest)
		rest = next
		switch {
		case !isParam && params != nil:
			return params, true
		case !isParam:
			if strings.EqualFold(name, scheme) {
				params = make(map[string]string)
			}
		case params != nil:
			params[strings.ToLower(name)] = value
		}
	}
	return params, params != nil
}

// nextAuthItem reads an auth-scheme or an auth-param (name=token or name="quoted string") from s
func nextAuthItem(s string) (name, value, rest string, isParam bool) {
	i := strings.IndexAny(s, " =,")
	if i < 0 {
		return s, "", "", false
	}
	name = s[:i]
	afterName := strings.TrimLeft(s[i:], " ")
	if strings.HasPrefix(afterName, "=") {
		// a token68 ends with "=" padding, an auth-param has a single "=" followed by its value
		padding := len(afterName) - len(strings.TrimLeft(afterName, "="))
		afterPadding := afterName[padding:]
		if padding > 1 || afterPadding == "" || strings.HasPrefix(afterPadding, ",") {
			return name, "", afterPadding, false
		}
	}
	if !strings.HasPrefix(afterName, "=") {
		return name, "", afterName, false
	}
	v := strings.TrimLeft(afterName[1:], " ")
	if !strings.HasPrefix(v, "\"") {
		end := strings.IndexAny(v, " ,")
		if end < 0 {
			return name, v, "", true
		}
		return name, v[:end], v[end:], true
	}
	var b strings.Builder
	for j := 1; j < len(v); j++ {
		switch v[j] {
		case '\\':
			if j+1 < len(v) {
				j++
				b.WriteByte(v[j])
			}
		case '"':
			return name, b.String(), v[j+1:], true
		default:
			b.WriteByte(v[j])
		}
	}
	return name, b.String(), "", true
}

// wellKnownUrl puts the well-known suffix between the host and the path (RFC 8414, RFC 9728)
func wellKnownUrl(u *url.URL, suffix string) string {
	return fmt.Sprintf("%s://%s/.well-known/%s%s", u.Scheme, u.Host, suffix, strings.TrimRight(u.Path, "/"))
}

// getJson returns false for a 404, so the caller can tell a document that is not served from a failure
func getJson(client *http.Client, endpoint string, target interface{}) (bool, error) {
	res, err := client.Get(endpoint)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		return false, fmt.Errorf("unexpected response from %s: %s", endpoint, res.Status)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(body, target); err != nil {
		return false, fmt.Errorf("invalid response from %s: %v", endpoint, err)
	}
	return true, nil
}
