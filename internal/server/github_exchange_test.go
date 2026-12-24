package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/giantswarm/mcp-oauth/providers/oidc"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/catalog"
)

// validatedContext is the context of a request that carried bearer, as the
// guarded handlers see it.
func validatedContext(t *testing.T, idp *privateIdP, bearer string) context.Context {
	t.Helper()
	o, err := newOAuth(OAuthConfig{Settings: oauthSettings(t, trustedIssuerEnvironment(idp))}, "/mcp", quiet())
	require.NoError(t, err)
	t.Cleanup(func() { o.shutdown(context.WithoutCancel(t.Context())) })
	var ctx context.Context
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/sources", nil)
	r.Header.Set("Authorization", "Bearer "+bearer)
	w := httptest.NewRecorder()
	o.protect(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).ServeHTTP(w, r)
	require.NotNil(t, ctx, "%d %s", w.Code, w.Body.String())
	return ctx
}

func TestGitHubExchange(t *testing.T) {
	idp := newPrivateIdP(t, "")
	personToken := idp.idToken(t, []string{"agent-platform"})
	person := validatedContext(t, idp, personToken)
	delegated := validatedContext(t, idp, idp.idTokenWith(t, []string{"agent-platform"}, map[string]any{"act": map[string]any{"iss": "https://muster.example.com", "sub": "agent"}}))
	for _, scenario := range []string{"success", "delegated caller", "unauthenticated caller", "no grant", "broker error", "redirect", "invalid token type", "refresh token", "missing expiry"} {
		t.Run(scenario, func(t *testing.T) {
			secretFile := filepath.Join(t.TempDir(), "client-secret")
			require.NoError(t, os.WriteFile(secretFile, []byte("fixture-secret"), 0o600))
			exchanges := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/token" {
					exchanges++
					require.Equal(t, http.MethodPost, r.Method)
					require.NoError(t, r.ParseForm())
					require.Equal(t, oidc.GrantTypeTokenExchange, r.Form.Get("grant_type"))
					require.Equal(t, personToken, r.Form.Get("subject_token"))
					require.Equal(t, oidc.TokenTypeIDToken, r.Form.Get("subject_token_type"))
					require.Equal(t, "manager-app", r.Form.Get("audience"))
					require.Empty(t, r.Form.Get("actor_token"))
					client, secret, ok := r.BasicAuth()
					require.True(t, ok)
					require.Equal(t, "manager-client", client)
					require.Equal(t, "fixture-secret", secret)
					switch scenario {
					case "no grant":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = fmt.Fprint(w, `{"error":"invalid_target","error_description":"do not expose fixture-secret"}`)
						return
					case "broker error":
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = fmt.Fprint(w, "do not expose verified-id-token fixture-secret")
						return
					case "redirect":
						w.Header().Set("Location", "/redirected")
						w.WriteHeader(http.StatusTemporaryRedirect)
						return
					}
					result := oidc.TokenExchangeResponse{AccessToken: "fixture-user-grant", TokenType: "Bearer", IssuedTokenType: oidc.TokenTypeAccessToken, ExpiresIn: 300} // #nosec G101 -- synthetic grants served by the test broker
					if scenario == "invalid token type" {
						result.IssuedTokenType = oidc.TokenTypeIDToken
					}
					if scenario == "refresh token" {
						result.RefreshToken = "fixture-refresh"
					}
					if scenario == "missing expiry" {
						result.ExpiresIn = 0
					}
					require.NoError(t, json.NewEncoder(w).Encode(result)) // #nosec G117 -- the fixture is a token endpoint
					return
				}
				t.Errorf("unexpected request %s: credentials never follow a redirect", r.URL.Path)
			})
			upstream := newLocalhostTLSServer(t, handler)
			defer upstream.Close()
			client := upstream.Client()
			client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
			var logs bytes.Buffer
			configuration := GitHubExchangeConfig{TokenEndpoint: localhostURL(upstream) + "/token", ClientID: "manager-client", ClientSecretFile: secretFile, Audience: "manager-app", Logger: slog.New(slog.NewTextHandler(&logs, nil))}
			ctx := person
			switch scenario {
			case "delegated caller":
				ctx = delegated
			case "unauthenticated caller":
				ctx = t.Context()
			}
			grant := newGitHubExchange(configuration, client)
			require.Equal(t, "manager-app", grant.App, "the audience is the App grant_required names")
			result, err := grant.Token(ctx)
			if scenario == "success" {
				require.NoError(t, err)
				require.Equal(t, "fixture-user-grant", result.Value) // #nosec G101 -- synthetic broker response
				_, err = grant.Token(ctx)
				require.NoError(t, err)
				require.Equal(t, 2, exchanges, "user grants are not cached")
				return
			}
			require.Error(t, err)
			require.Empty(t, result.Value)
			for _, value := range []string{personToken, "fixture-secret", "fixture-user-grant", "fixture-refresh"} {
				require.NotContains(t, err.Error(), value)
			}
			if scenario == "no grant" {
				refusal, ok := errors.AsType[*catalog.ErrGrantRequired](err)
				require.True(t, ok)
				require.Equal(t, "manager-app", refusal.App)
				require.Contains(t, logs.String(), "status=400")
				require.Contains(t, logs.String(), "error=invalid_target")
			}
			if scenario == "broker error" {
				require.Contains(t, logs.String(), "GitHub token exchange")
			}
			if scenario == "delegated caller" || scenario == "unauthenticated caller" {
				require.ErrorIs(t, err, catalog.ErrForbidden)
				require.Zero(t, exchanges)
			}
		})
	}
}

func TestGitHubExchangeConfiguration(t *testing.T) {
	valid := GitHubExchangeConfig{TokenEndpoint: "https://broker.example.com/oauth/token", ClientID: "manager", ClientSecretFile: "/mounted/client-secret", Audience: "manager-app"} // #nosec G101 -- configuration fixture with a path, no secret value
	require.NoError(t, valid.Validate())
	for _, endpoint := range []string{"http://broker.example.com/token", "https://user:password@broker.example.com/token", "https://broker.example.com/token?credential=value", "https://broker.example.com/token#fragment", "/token"} {
		configuration := valid
		configuration.TokenEndpoint = endpoint
		require.Error(t, configuration.Validate())
	}
	configuration := valid
	configuration.ClientSecretFile = ""
	require.Error(t, configuration.Validate())
	configuration = valid
	configuration.Audience = ""
	require.Error(t, configuration.Validate())
	configuration = valid
	configuration.ClientID, configuration.ClientIDFile = "", "/mounted/client-id"
	require.NoError(t, configuration.Validate(), "the client ID may come from a file")
	configuration.ClientIDFile = ""
	require.Error(t, configuration.Validate())
}

// The client ID flag wins; without it the mounted file is read at startup,
// and neither fails the start.
func TestGitHubExchangeClientID(t *testing.T) {
	file := filepath.Join(t.TempDir(), "client-id")
	require.NoError(t, os.WriteFile(file, []byte("from-file\n"), 0o600))
	id, err := GitHubExchangeConfig{ClientID: "from-flag", ClientIDFile: file}.resolveClientID()
	require.NoError(t, err)
	require.Equal(t, "from-flag", id)
	id, err = GitHubExchangeConfig{ClientIDFile: file}.resolveClientID()
	require.NoError(t, err)
	require.Equal(t, "from-file", id)
	_, err = GitHubExchangeConfig{ClientIDFile: filepath.Join(t.TempDir(), "absent")}.resolveClientID()
	require.Error(t, err)
}

func TestGitHubExchangeRefusesIPLiteralPrivateEndpoint(t *testing.T) {
	requests := 0
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer upstream.Close()
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	require.NoError(t, os.WriteFile(secretFile, []byte("fixture-secret"), 0o600))
	configuration := GitHubExchangeConfig{TokenEndpoint: upstream.URL + "/token", ClientID: "manager-client", ClientSecretFile: secretFile, Audience: "manager-app"}
	idp := newPrivateIdP(t, "")
	ctx := validatedContext(t, idp, idp.idToken(t, []string{"agent-platform"}))

	result, err := newGitHubExchange(configuration, upstream.Client()).Token(ctx)
	require.Error(t, err)
	require.Empty(t, result.Value)
	require.Zero(t, requests, "the endpoint is refused before any request")
}
