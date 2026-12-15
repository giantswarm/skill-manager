package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giantswarm/mcp-oauth/oauthconfig"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/api"
	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/catalog/catalogtest"
)

// A 2025-11-25 client declares URL mode elicitation at initialize only, so
// its session keeps that capability for the call that needs the connect URL,
// and serves no other caller.
func TestLegacyClientIsAskedWithTheConnectURLInItsSession(t *testing.T) {
	idp := newPrivateIdP(t, "")
	environment := trustedIssuerEnvironment(idp)
	environment["OAUTH_ISSUER"] = "https://skill-manager.example"
	environment["OAUTH_ENCRYPTION_KEY"] = testEncryptionKey(t)
	cfg := OAuthConfig{Settings: oauthSettings(t, environment)}
	secret := filepath.Join(t.TempDir(), "client-secret")
	require.NoError(t, os.WriteFile(secret, []byte("app-secret\n"), 0o600))
	grants, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client", ClientSecretFile: secret, App: "skills-app", Logger: quiet()})
	require.NoError(t, err)
	sealer, err := oauthconfig.NewRequestStateSealerFromEnv()
	require.NoError(t, err)
	elicitor, err := urlelicitationmcpgo.New(sealer)
	require.NoError(t, err)
	svc := catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{}).WithGitHubGrant(grants.Grant())
	srv, err := New(Config{Addr: "127.0.0.1:0", OAuth: &cfg, GitHubGrants: grants}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", elicitor, quiet()), quiet())
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		srv.oauth.shutdown(ctx)
	})

	post := func(bearer, session, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			r.Header.Set("Mcp-Session-Id", session)
			r.Header.Set("Mcp-Protocol-Version", "2025-11-25")
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	alice := idp.idToken(t, []string{"agent-platform"})
	initialized := post(alice, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",`+
		`"capabilities":{"elicitation":{"url":{}}},"clientInfo":{"name":"t","version":"0"}}}`)
	require.Equal(t, http.StatusOK, initialized.Code, initialized.Body.String())
	session := initialized.Header().Get("Mcp-Session-Id")
	require.NotEmpty(t, session)
	require.Equal(t, http.StatusAccepted, post(alice, session, `{"jsonrpc":"2.0","method":"notifications/initialized"}`).Code)

	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + api.ToolResolveSkills + `","arguments":{"skills":[` +
		`{"name":"secret","path":"secret","git":{"url":"` + catalogtest.PrivateRepo + `","ref":"main"}}]}}}`
	answer := post(alice, session, call)
	require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
	require.Contains(t, answer.Body.String(), `"code":-32042`, "a URL elicitation required error, not a tool error")
	require.Contains(t, answer.Body.String(), "https://skill-manager.example/connect/github")

	someoneElse := idp.idTokenWith(t, []string{"agent-platform"}, map[string]any{"sub": "sub-someone-else"})
	require.Equal(t, http.StatusNotFound, post(someoneElse, session, call).Code, "the session serves its own caller only")
}
