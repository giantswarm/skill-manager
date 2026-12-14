package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/providers"
	"github.com/giantswarm/mcp-oauth/thirdparty"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/giantswarm/skill-manager/internal/api"
	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/catalog/catalogtest"
	"github.com/giantswarm/skill-manager/internal/identity"
)

var alice = providers.SubjectIdentifier{Issuer: "https://dex.example", Subject: "alice-sub"}

// subjects names alice, and nobody else, at the provider.
type subjects struct{}

func (subjects) SubjectIdentifier(user *providers.UserInfo) (providers.SubjectIdentifier, error) {
	if user == nil || user.ID != alice.Subject {
		return providers.SubjectIdentifier{}, errors.New("no subject identifier")
	}
	return alice, nil
}

// grantStore holds grants by key; calls counts the lookups.
type grantStore struct {
	mu     sync.Mutex
	tokens map[thirdparty.GrantKey]string
	calls  int
	err    error
}

func (s *grantStore) Token(_ context.Context, key thirdparty.GrantKey) (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	if token, ok := s.tokens[key]; ok {
		return &oauth2.Token{AccessToken: token}, nil
	}
	return nil, &thirdparty.AuthorizationRequiredError{ConnectURL: "https://skill-manager.example/connect/github?for=" + key.Owner.Subject}
}

func (s *grantStore) Delete(_ context.Context, key thirdparty.GrantKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, key)
	return nil
}

func (s *grantStore) has(key thirdparty.GrantKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.tokens[key]
	return ok
}

func (s *grantStore) save(key thirdparty.GrantKey, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokens == nil {
		s.tokens = map[thirdparty.GrantKey]string{}
	}
	s.tokens[key] = token
}

type connectLinks struct{}

func (connectLinks) URL(key thirdparty.GrantKey) (string, error) {
	return "https://skill-manager.example/connect/github?for=" + key.Owner.Subject, nil
}

var aliceKey = thirdparty.GrantKey{Owner: alice, Client: githubRegistration}

func newGrants(t *testing.T, store *grantStore, fallback *catalog.GitHubGrant) *GitHubGrants {
	t.Helper()
	g, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client", ClientSecretFile: "/secret", App: "skills-app", Fallback: fallback})
	require.NoError(t, err)
	g.runtime.Store(&grantRuntime{server: subjects{}, grants: store, store: store, flow: connectLinks{}})
	return g
}

// asPerson is a call of the person whose validated token names subject.
func asPerson(ctx context.Context, subject string, delegated bool) context.Context {
	ctx = identity.ContextWith(ctx, &identity.Identity{Subject: subject, Delegated: delegated})
	return handler.ContextWithUserInfo(ctx, &providers.UserInfo{ID: subject})
}

func requireAsked(t *testing.T, err error) {
	t.Helper()
	grant, ok := errors.AsType[*catalog.ErrGrantRequired](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, "https://skill-manager.example/connect/github?for=alice-sub", grant.ConnectURL)
	require.Equal(t, "skills-app", grant.App)
	require.NotContains(t, grant.Reason, grant.ConnectURL, "the connect URL never reaches a tool result")
}

func TestGrantsIsTheStoredGrantOfTheCaller(t *testing.T) {
	store := &grantStore{}
	store.save(aliceKey, "ghu-alice")
	g := newGrants(t, store, nil)

	token, err := g.Grant().Token(asPerson(t.Context(), alice.Subject, false))
	require.NoError(t, err)
	require.Equal(t, "ghu-alice", token.Value)
	requireAsked(t, token.Refused(t.Context()))
	require.False(t, store.has(aliceKey), "the grant GitHub refused is dropped")
}

func TestGrantsAsksWithTheConnectURLWhenNoneIsStored(t *testing.T) {
	_, err := newGrants(t, &grantStore{}, nil).Grant().Token(asPerson(t.Context(), alice.Subject, false))
	requireAsked(t, err)
}

func TestGrantsRefusesBeforeAnyLookup(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"an agent acting for the person": asPerson(t.Context(), alice.Subject, true),
		"no identity":                    t.Context(),
		"no subject identifier":          asPerson(t.Context(), "mapped-name", false),
	} {
		t.Run(name, func(t *testing.T) {
			store := &grantStore{}
			store.save(aliceKey, "ghu-alice")
			fallback := &catalog.GitHubGrant{Token: func(context.Context) (catalog.UserToken, error) {
				t.Fatal("muster's grant is not asked")
				return catalog.UserToken{}, nil
			}}
			_, err := newGrants(t, store, fallback).Grant().Token(ctx)
			require.ErrorIs(t, err, catalog.ErrForbidden)
			require.Zero(t, store.calls)
		})
	}
}

func TestGrantsFallsBackToMustersGrant(t *testing.T) {
	musterToken := func(value string, err error) *catalog.GitHubGrant {
		return &catalog.GitHubGrant{App: "skills-app", Token: func(context.Context) (catalog.UserToken, error) {
			return catalog.UserToken{Value: value}, err
		}}
	}
	ctx := asPerson(t.Context(), alice.Subject, false)

	store := &grantStore{}
	token, err := newGrants(t, store, musterToken("ghu-muster", nil)).Grant().Token(ctx)
	require.NoError(t, err)
	require.Equal(t, "ghu-muster", token.Value)
	requireAsked(t, token.Refused(ctx))

	_, err = newGrants(t, &grantStore{}, musterToken("", &catalog.ErrGrantRequired{App: "skills-app", Reason: "grant it in muster"})).Grant().Token(ctx)
	requireAsked(t, err)

	_, err = newGrants(t, &grantStore{}, musterToken("", errors.New("broker unavailable"))).Grant().Token(ctx)
	requireAsked(t, err)

	store = &grantStore{}
	store.save(aliceKey, "ghu-alice")
	token, err = newGrants(t, store, musterToken("ghu-muster", nil)).Grant().Token(ctx)
	require.NoError(t, err)
	require.Equal(t, "ghu-alice", token.Value, "skill-manager's own grant comes first")
}

func TestGrantsStoreFailureIsNoAsk(t *testing.T) {
	store := &grantStore{err: errors.New("sealed record does not open")}
	_, err := newGrants(t, store, nil).Grant().Token(asPerson(t.Context(), alice.Subject, false))
	require.EqualError(t, err, "GitHub authorization is unavailable")
}

func TestAcceptedRetryWaitsForTheSavedGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &grantStore{}
		g := newGrants(t, store, nil)
		ctx := catalog.ContextWithConnectAccepted(asPerson(t.Context(), alice.Subject, false))
		go func() {
			time.Sleep(5 * time.Second)
			store.save(aliceKey, "ghu-alice")
			g.saved.notify(context.Background(), aliceKey)
		}()
		token, err := g.Grant().Token(ctx)
		require.NoError(t, err)
		require.Equal(t, "ghu-alice", token.Value)
		require.Empty(t, g.saved.waiting, "the wait is unregistered")
	})
}

func TestAcceptedRetryAsksAgainOnceTheWaitPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGrants(t, &grantStore{}, nil)
		ctx := catalog.ContextWithConnectAccepted(asPerson(t.Context(), alice.Subject, false))
		start := time.Now()
		_, err := g.Grant().Token(ctx)
		requireAsked(t, err)
		require.Equal(t, DefaultGrantWait, time.Since(start))

		bob := thirdparty.GrantKey{Owner: providers.SubjectIdentifier{Issuer: alice.Issuer, Subject: "bob-sub"}, Client: githubRegistration}
		go func() {
			time.Sleep(time.Second)
			g.saved.notify(context.Background(), bob)
		}()
		start = time.Now()
		_, err = g.Grant().Token(ctx)
		requireAsked(t, err)
		require.Equal(t, DefaultGrantWait, time.Since(start), "another person's grant wakes nothing")
	})
}

func TestAcceptedRetryWaitsForTheGrantThatReplacesARefusedOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &grantStore{}
		store.save(aliceKey, "ghu-revoked")
		g := newGrants(t, store, nil)
		person := asPerson(t.Context(), alice.Subject, false)

		token, err := g.Grant().Token(person)
		require.NoError(t, err)
		requireAsked(t, token.Refused(person))

		go func() {
			time.Sleep(5 * time.Second)
			store.save(aliceKey, "ghu-alice")
			g.saved.notify(context.Background(), aliceKey)
		}()
		start := time.Now()
		token, err = g.Grant().Token(catalog.ContextWithConnectAccepted(person))
		require.NoError(t, err)
		require.Equal(t, "ghu-alice", token.Value)
		require.Equal(t, 5*time.Second, time.Since(start))
	})
}

func TestNegativeWaitDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client", ClientSecretFile: "/secret", App: "skills-app", Wait: -1})
		require.NoError(t, err)
		g.runtime.Store(&grantRuntime{server: subjects{}, grants: &grantStore{}, store: &grantStore{}, flow: connectLinks{}})
		start := time.Now()
		_, err = g.Grant().Token(catalog.ContextWithConnectAccepted(asPerson(t.Context(), alice.Subject, false)))
		requireAsked(t, err)
		require.Zero(t, time.Since(start))
		require.Empty(t, g.saved.waiting)
	})
}

func TestFirstCallDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := newGrants(t, &grantStore{}, nil).Grant().Token(asPerson(t.Context(), alice.Subject, false))
		requireAsked(t, err)
		require.Zero(t, time.Since(start))
	})
}

func TestGrantsNeedsTheAppsClientCredentials(t *testing.T) {
	_, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client"})
	require.Error(t, err)
	_, err = NewGitHubGrants(GitHubGrantsConfig{ClientSecretFile: "/secret"})
	require.Error(t, err)
}

// testEncryptionKey is a random 32-byte key in base64.
func testEncryptionKey(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(key)
}

func TestServerServesTheConnectFlowOnTheIssuer(t *testing.T) {
	idp := newFakeIdP(t)
	environment := dexEnvironment(idp.issuer, idp.caFile)
	environment["OAUTH_ISSUER"] = "https://skill-manager.example"
	environment["OAUTH_ENCRYPTION_KEY"] = testEncryptionKey(t)
	cfg := OAuthConfig{Settings: oauthSettings(t, environment)}
	secret := filepath.Join(t.TempDir(), "client-secret")
	require.NoError(t, os.WriteFile(secret, []byte("app-secret\n"), 0o600))
	own, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client", ClientSecretFile: secret, App: "skills-app"})
	require.NoError(t, err)
	svc := catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{})
	srv, err := New(Config{Addr: "127.0.0.1:0", OAuth: &cfg, GitHubGrants: own}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil, nil), quiet())
	require.NoError(t, err)
	t.Cleanup(func() { srv.oauth.shutdown(context.Background()) })

	_, err = own.Grant().Token(handler.ContextWithUserInfo(identity.ContextWith(t.Context(), &identity.Identity{Subject: "alice-sub"}),
		&providers.UserInfo{ID: "alice-sub", Issuer: idp.issuer, TokenSource: providers.TokenSourceTrustedIssuer}))
	grant, ok := errors.AsType[*catalog.ErrGrantRequired](err)
	require.True(t, ok, "%v", err)
	connectURL, err := url.Parse(grant.ConnectURL)
	require.NoError(t, err)
	require.Equal(t, "skill-manager.example", connectURL.Host)
	require.Equal(t, ConnectPath, connectURL.Path)

	for _, path := range []string{ConnectPath, RedirectionPath} {
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://skill-manager.example"+path, nil))
		require.Equal(t, http.StatusBadRequest, recorder.Code, "%s without its link or state is refused, not unauthorized: %s", path, recorder.Body)
	}
}

func TestServerRefusesGitHubGrantsWithoutOAuth(t *testing.T) {
	own, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client", ClientSecretFile: "/secret"})
	require.NoError(t, err)
	svc := catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{})
	_, err = New(Config{Addr: "127.0.0.1:0", GitHubGrants: own}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil, nil), quiet())
	require.Error(t, err)
}
