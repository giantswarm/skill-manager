package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/mcp-oauth/oauthconfig"
	oauthserver "github.com/giantswarm/mcp-oauth/server"

	"github.com/giantswarm/skill-manager/internal/api"
	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/catalog/catalogtest"
	"github.com/giantswarm/skill-manager/internal/identity"
)

// fakeIdP is a minimal OIDC issuer on https://localhost: a discovery
// document, enough for mcp-oauth's Dex provider to boot.
type fakeIdP struct {
	issuer string
	caFile string
	srv    *httptest.Server
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	idp := &fakeIdP{}
	mux := http.NewServeMux()
	mux.HandleFunc("/dex/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                idp.issuer,
			"authorization_endpoint":                idp.issuer + "/auth",
			"token_endpoint":                        idp.issuer + "/token",
			"userinfo_endpoint":                     idp.issuer + "/userinfo",
			"jwks_uri":                              idp.issuer + "/keys",
			"response_types_supported":              []string{"code"},
			"scopes_supported":                      []string{"openid", "email", "profile", "groups", "offline_access"},
			"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic"},
		})
	})

	// mcp-oauth rejects IP-literal issuers; a hostname that resolves to loopback
	// (localhost, like the agentlab Dex) boots the provider. httptest's
	// certificate has no localhost SAN, so mint one.
	srv := httptest.NewUnstartedServer(mux)
	cert := selfSignedLocalhost(t)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	idp.srv = srv
	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	require.NoError(t, err)
	idp.issuer = "https://localhost:" + port + "/dex"

	caPath := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600))
	idp.caFile = caPath
	return idp
}

func selfSignedLocalhost(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func (f *fakeIdP) config(t *testing.T) OAuthConfig {
	t.Helper()
	return OAuthConfig{Settings: oauthSettings(t, dexEnvironment(f.issuer, f.caFile))}
}

// dexEnvironment is the OAUTH_* configuration of a Dex at issuer whose
// forwarded ID tokens for the platform client are accepted.
func dexEnvironment(issuer, caFile string) map[string]string {
	return map[string]string{
		"OAUTH_ISSUER":                              "http://localhost:8080",
		"OAUTH_PROVIDER":                            "dex",
		"OAUTH_DEX_ISSUER_URL":                      issuer,
		"OAUTH_DEX_CLIENT_ID":                       "agent-platform",
		"OAUTH_DEX_CLIENT_SECRET":                   "lab-only",
		"OAUTH_DEX_CA_FILE":                         caFile,
		"OAUTH_TRUSTED_AUDIENCES":                   "agent-platform",
		"OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true",
	}
}

// oauthSettings reads mcp-oauth's settings from environment the way the
// serve command does.
func oauthSettings(t *testing.T, environment map[string]string) oauthconfig.Settings {
	t.Helper()
	for _, name := range []string{"OAUTH_TRUSTED_ISSUERS", "OAUTH_TRUSTED_AUDIENCES", "OAUTH_ENABLE_AUTHORIZATION_SERVER",
		"OAUTH_AUTHORIZATION_SERVERS", "OAUTH_ALLOW_PRIVATE_IP_JWKS_HOSTS", "OAUTH_PROVIDER"} {
		t.Setenv(name, "")
	}
	for name, value := range environment {
		t.Setenv(name, value)
	}
	settings, err := oauthconfig.SettingsFromEnv()
	require.NoError(t, err)
	return settings
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// TestForwardedIDTokenBecomesTheCaller is the platform path: muster (or the
// portal through the gateway) forwards the provider's ID token; once
// mcp-oauth has validated it, the request carries the caller and the token.
// It holds both for the deprecated trusted audiences and for a trusted
// issuer marked as the OpenID Provider, which the chart renders.
func TestForwardedIDTokenBecomesTheCaller(t *testing.T) {
	idp := newPrivateIdP(t, "")
	for name, environment := range map[string]map[string]string{
		"trusted audiences": dexEnvironment(idp.issuer, idp.caFile),
		"trusted issuer":    trustedIssuerEnvironment(idp),
	} {
		t.Run(name, func(t *testing.T) {
			o, err := newOAuth(OAuthConfig{Settings: oauthSettings(t, environment)}, "/mcp", quiet())
			require.NoError(t, err)
			require.True(t, o.server.Config.EnableClientIDMetadataDocuments)
			t.Cleanup(func() { o.shutdown(context.WithoutCancel(t.Context())) })

			var seen struct {
				id    *identity.Identity
				token string
				ok    bool
			}
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen.id, seen.ok = identity.FromContext(r.Context())
				seen.token, _ = identity.TokenFromContext(r.Context())
				w.WriteHeader(http.StatusNoContent)
			})
			call := func(bearer string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, "/v1/sources", nil)
				if bearer != "" {
					req.Header.Set("Authorization", "Bearer "+bearer)
				}
				rec := httptest.NewRecorder()
				o.protect(next).ServeHTTP(rec, req)
				return rec
			}

			forwarded := idp.idToken(t, []string{"agent-platform"})
			rec := call(forwarded)
			require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
			require.True(t, seen.ok, "the caller reaches the handler")
			assert.Equal(t, "admin@lab.local", seen.id.Email)
			assert.Equal(t, "sub-admin", seen.id.Subject)
			assert.Equal(t, []string{"platform-admins"}, seen.id.Groups)
			assert.Equal(t, identity.SourceSSO, seen.id.Source)
			assert.False(t, seen.id.Delegated)
			assert.Equal(t, forwarded, seen.token, "the forwarded ID token is the caller's token")

			assert.Equal(t, http.StatusUnauthorized, call(idp.idToken(t, []string{"portal-client"})).Code, "an untrusted audience is refused")
			assert.Equal(t, http.StatusUnauthorized, call("").Code, "no token, no caller")
		})
	}
}

// trustedIssuerEnvironment is the OAUTH_* configuration the chart renders:
// the provider as a trusted issuer marked as the OpenID Provider.
func trustedIssuerEnvironment(idp *privateIdP) map[string]string {
	environment := dexEnvironment(idp.issuer, idp.caFile)
	environment["OAUTH_TRUSTED_AUDIENCES"] = ""
	environment["OAUTH_TRUSTED_ISSUERS"] = `[{"issuer":"` + idp.issuer + `","jwksURI":"` + idp.issuer + `/keys","audiences":["agent-platform"],` +
		`"acceptedTypHeaders":["","JWT"],"openIDProvider":true,"allowPrivateIPJWKSHosts":["` + privateIssuerHost + `"],"caFile":"` + idp.caFile + `"}]`
	return environment
}

// An ID token carrying act marks the caller as delegated, so the person's
// GitHub grant is never fetched for it. mcp-oauth admits a delegated token
// only through a trusted issuer.
func TestAttachIdentityMarksDelegatedCallers(t *testing.T) {
	idp := newPrivateIdP(t, "")
	o, err := newOAuth(OAuthConfig{Settings: oauthSettings(t, trustedIssuerEnvironment(idp))}, "/mcp", quiet())
	require.NoError(t, err)
	t.Cleanup(func() { o.shutdown(context.WithoutCancel(t.Context())) })
	for _, scenario := range []struct {
		extra     map[string]any
		delegated bool
	}{
		{},
		{extra: map[string]any{"act": map[string]any{"iss": "https://muster.example.com", "sub": "agent"}}, delegated: true},
	} {
		var seen *identity.Identity
		h := o.protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen, _ = identity.FromContext(r.Context())
		}))
		req := httptest.NewRequest(http.MethodGet, "/v1/sources", nil)
		req.Header.Set("Authorization", "Bearer "+idp.idTokenWith(t, []string{"agent-platform"}, scenario.extra))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.NotNil(t, seen, "%d %s %s", rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Body.String())
		require.Equal(t, scenario.delegated, seen.Delegated)
	}
}

// Without a validated user nothing is attached.
func TestAttachIdentityWithoutUser(t *testing.T) {
	o := &oauthRuntime{log: quiet()}
	rec := httptest.NewRecorder()
	o.attachIdentity(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sources", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestProtectedResources(t *testing.T) {
	advertised := []string{"https://dex.example.com"}
	configuration := &oauthserver.Config{Issuer: "https://sm.example.com", ResourceMetadataByPath: map[string]oauthserver.ProtectedResourceConfig{
		"/":    {ResourceIdentifier: "https://sm.example.com", AuthorizationServers: advertised},
		"/mcp": {ResourceIdentifier: "https://sm.example.com/mcp", ScopesSupported: []string{"skills"}},
	}}
	assert.Equal(t, map[string]oauthserver.ProtectedResourceConfig{
		"/":        {ResourceIdentifier: "https://sm.example.com", AuthorizationServers: advertised},
		"/mcp":     {ResourceIdentifier: "https://sm.example.com/mcp", ScopesSupported: []string{"skills"}},
		api.Prefix: {AuthorizationServers: advertised},
	}, protectedResources(configuration, "/mcp"), "a configured path keeps its entry; an added one advertises the main resource's servers")
	assert.Len(t, configuration.ResourceMetadataByPath, 2, "the configuration is not changed")

	assert.Equal(t, map[string]oauthserver.ProtectedResourceConfig{api.Prefix: {}, "/mcp": {}},
		protectedResources(&oauthserver.Config{Issuer: "https://sm.example.com"}, "/mcp"), "nothing advertised: the server's own issuer")
}

// TestServerGuardsRESTAndMCPButNotProbes wires OAuth through the assembled
// server: probes and the OAuth metadata stay open, the API and the MCP
// endpoint demand a token.
func TestServerGuardsRESTAndMCPButNotProbes(t *testing.T) {
	idp := newFakeIdP(t)
	svc := catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{})
	cfg := idp.config(t)
	srv, err := New(Config{Addr: "127.0.0.1:0", OAuth: &cfg}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil, nil), quiet())
	require.NoError(t, err)
	t.Cleanup(func() { srv.oauth.shutdown(context.Background()) })
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	status := func(method, path, bearer string) int {
		req, err := http.NewRequest(method, ts.URL+path, nil)
		require.NoError(t, err)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/healthz", ""))
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/readyz", ""))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/v1/sources", ""), "REST needs a token")
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodPost, "/mcp", ""), "MCP needs a token")
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/.well-known/oauth-authorization-server", ""), "metadata stays public")

}

func TestBearerTokenMatchesTheSchemeCaseInsensitively(t *testing.T) {
	for header, want := range map[string]string{
		"Bearer abc":   "abc",
		"bearer abc":   "abc",
		"BEARER  abc ": "abc",
		"Basic abc":    "",
		"Bearer":       "",
		"":             "",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", header)
		assert.Equal(t, want, bearerToken(r), header)
	}
}

// newLocalhostTLSServer serves TLS with a certificate that covers the
// hostname localhost.
func newLocalhostTLSServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{selfSignedLocalhost(t)}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// localhostURL is the server's base URL with the hostname localhost.
func localhostURL(srv *httptest.Server) string {
	return strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
}

// With the authorization server off the server starts without a Dex client,
// validates a forwarded Dex ID token as a trusted issuer's, advertises Dex in
// its protected resource metadata and serves no authorization server
// endpoint.
func TestResourceServerOnlyValidatesForwardedDexToken(t *testing.T) {
	idp := newPrivateIdP(t, "")
	environment := map[string]string{
		"OAUTH_ISSUER":                      "https://skills.example.com",
		"OAUTH_ENABLE_AUTHORIZATION_SERVER": "false",
		"OAUTH_AUTHORIZATION_SERVERS":       idp.issuer,
		"OAUTH_TRUSTED_ISSUERS": `[{"issuer":"` + idp.issuer + `","jwksURI":"` + idp.issuer + `/keys","audiences":["agent-platform"],` +
			`"acceptedTypHeaders":["","JWT"],"openIDProvider":true,"allowPrivateIPJWKSHosts":["` + privateIssuerHost + `"],"caFile":"` + idp.caFile + `"}]`,
		"OAUTH_PROVIDER":                            "",
		"OAUTH_DEX_ISSUER_URL":                      "",
		"OAUTH_DEX_CLIENT_ID":                       "",
		"OAUTH_DEX_CLIENT_SECRET":                   "",
		"OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "",
	}
	cfg := OAuthConfig{Settings: oauthSettings(t, environment)}
	require.Nil(t, cfg.Settings.Dex, "no Dex client")
	svc := catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{})
	srv, err := New(Config{Addr: "127.0.0.1:0", OAuth: &cfg}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil, nil), quiet())
	require.NoError(t, err)
	t.Cleanup(func() { srv.oauth.shutdown(context.WithoutCancel(t.Context())) })
	require.True(t, srv.oauth.server.Config.DisableAuthorizationServer)

	call := func(path, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := call("/v1/sources", idp.idToken(t, []string{"agent-platform"}))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, http.StatusUnauthorized, call("/v1/sources", idp.idToken(t, []string{"portal-client"})).Code, "an untrusted audience is refused")
	assert.Equal(t, http.StatusUnauthorized, call("/v1/sources", "").Code)

	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource/v1"} {
		rec := call(path, "")
		assert.Equal(t, http.StatusOK, rec.Code, path)
		assert.Contains(t, rec.Body.String(), `"authorization_servers":["`+idp.issuer+`"]`, path)
	}
	for _, path := range []string{"/.well-known/oauth-authorization-server", "/oauth/authorize", "/oauth/token", "/oauth/register", "/oauth/callback", "/oauth/introspect"} {
		assert.Equal(t, http.StatusNotFound, call(path, "").Code, path)
	}
}

// The authorization server, when on, serves no token introspection.
func TestIntrospectionIsOff(t *testing.T) {
	idp := newPrivateIdP(t, "")
	cfg := idp.config(t)
	svc := catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{})
	srv, err := New(Config{Addr: "127.0.0.1:0", OAuth: &cfg}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil, nil), quiet())
	require.NoError(t, err)
	t.Cleanup(func() { srv.oauth.shutdown(context.WithoutCancel(t.Context())) })
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/introspect", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
