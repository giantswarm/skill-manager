package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/providers"
	"github.com/giantswarm/mcp-oauth/thirdparty"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/api"
	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/catalog/catalogtest"
	"github.com/giantswarm/skill-manager/internal/skills"
)

func gitLabHost(t *testing.T, name, webURL string) *skills.GitLab {
	t.Helper()
	host, err := skills.NewGitLab(skills.GitLabConfig{Name: name, URL: webURL})
	require.NoError(t, err)
	return host
}

func newGitLabGrants(t *testing.T, store *grantStore) *Grants {
	t.Helper()
	g, err := NewGitLabGrants(GitLabGrantsConfig{Host: gitLabHost(t, "corp", "https://gitlab.example.com"), ClientID: "app", ClientSecretFile: "/secret"})
	require.NoError(t, err)
	g.runtime.Store(&grantRuntime{keys: subjects{}, grants: store})
	return g
}

// Each host has its own grant: GitHub's is never handed out for GitLab, and
// the ask does not say that the project exists.
func TestGitLabGrantIsItsOwn(t *testing.T) {
	store := newGrantStore(t)
	store.save(aliceKey, "ghu-alice")
	g := newGitLabGrants(t, store)
	user := asUser(t.Context(), alice.Subject, false)

	_, err := g.Grant().Token(user)
	required, ok := errors.AsType[*catalog.ErrGrantRequired](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, "corp", required.App)
	require.Equal(t, "a project that is not public is read with your own GitLab (gitlab.example.com) authorization of skill-manager: connect it at the link you are shown, then call again", required.Reason)

	key := thirdparty.GrantKey{Owner: alice, Client: "corp"}
	store.save(key, "glat-alice")
	token, err := g.Grant().Token(user)
	require.NoError(t, err)
	require.Equal(t, "glat-alice", token.Value)
	require.Error(t, token.Refused(user))
	require.Empty(t, store.has(t, key), "the grant GitLab refused is dropped")
	require.Equal(t, "ghu-alice", store.has(t, aliceKey))

	_, err = g.Grant().Token(asUser(t.Context(), alice.Subject, true))
	require.ErrorIs(t, err, catalog.ErrForbidden)
	require.ErrorContains(t, err, "your own GitLab (gitlab.example.com) grant")
}

// A retry that accepted GitHub's connect URL does not wait at GitLab.
func TestAcceptedRetryWaitsAtItsHostOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGitLabGrants(t, newGrantStore(t))
		user := asUser(t.Context(), alice.Subject, false)
		start := time.Now()
		_, err := g.Grant().Token(catalog.ContextWithConnectAccepted(user, githubRegistration))
		require.Error(t, err)
		require.Zero(t, time.Since(start))
		_, err = g.Grant().Token(catalog.ContextWithConnectAccepted(user, "corp"))
		require.Error(t, err)
		require.Equal(t, DefaultGrantWait, time.Since(start))
	})
}

func TestGitLabGrantsNeedTheApplicationsCredentials(t *testing.T) {
	host := gitLabHost(t, "corp", "https://gitlab.example.com")
	for _, config := range []GitLabGrantsConfig{{ClientID: "app", ClientSecretFile: "/secret"}, {Host: host, ClientID: "app"}, {Host: host, ClientSecretFile: "/secret"}} {
		_, err := NewGitLabGrants(config)
		require.Error(t, err)
	}
}

// One server serves the connect flow of every host, each at its own name and
// authorization server.
func TestServerServesTheConnectFlowOfEveryHost(t *testing.T) {
	idp := newFakeIdP(t)
	environment := dexEnvironment(idp.issuer, idp.caFile)
	environment["OAUTH_ISSUER"] = "https://skill-manager.example"
	environment["OAUTH_ENCRYPTION_KEY"] = testEncryptionKey(t)
	cfg := OAuthConfig{Settings: oauthSettings(t, environment)}
	secret := filepath.Join(t.TempDir(), "client-secret")
	require.NoError(t, os.WriteFile(secret, []byte("app-secret\n"), 0o600))
	github, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client", ClientSecretFile: secret, App: "skills-app"})
	require.NoError(t, err)
	list := []*Grants{github}
	for name, webURL := range map[string]string{"corp": "https://gitlab.example.com", "partner": "https://git.example.org:8443/gitlab"} {
		g, err := NewGitLabGrants(GitLabGrantsConfig{Host: gitLabHost(t, name, webURL), ClientID: "app-" + name, ClientSecretFile: secret})
		require.NoError(t, err)
		list = append(list, g)
	}
	svc := catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{})
	srv, err := New(Config{Addr: "127.0.0.1:0", OAuth: &cfg, Grants: list}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil), quiet())
	require.NoError(t, err)
	t.Cleanup(func() { srv.oauth.shutdown(context.Background()) })

	user := handler.ContextWithUserInfo(t.Context(), &providers.UserInfo{ID: "alice-sub", Issuer: idp.issuer, TokenSource: providers.TokenSourceTrustedIssuer})
	for _, g := range list {
		_, err := g.Grant().Token(user)
		required, ok := errors.AsType[*catalog.ErrGrantRequired](err)
		require.True(t, ok, "%v", err)
		connectURL, err := url.Parse(required.ConnectURL)
		require.NoError(t, err)
		require.Equal(t, "/connect/"+g.Host().Name, connectURL.Path)
		for _, path := range []string{connectURL.Path, connectURL.Path + "/callback"} {
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://skill-manager.example"+path, nil))
			require.Equal(t, http.StatusBadRequest, recorder.Code, path)
		}
	}
	saved, stop := list[1].saved.watch(thirdparty.GrantKey{Owner: alice, Client: list[1].Host().Name})
	defer stop()
	require.NotNil(t, saved)

	duplicate, err := NewGitLabGrants(GitLabGrantsConfig{Host: gitLabHost(t, "corp", "https://other.example.com"), ClientID: "app", ClientSecretFile: secret})
	require.NoError(t, err)
	_, err = New(Config{Addr: "127.0.0.1:0", OAuth: &cfg, Grants: append(list, duplicate)}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil), quiet())
	require.ErrorContains(t, err, `two Git hosts are named "corp"`)
}
