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
	"github.com/giantswarm/mcp-oauth/storage/memory"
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

func (subjects) UserGrantKey(ctx context.Context, registration string) (thirdparty.GrantKey, error) {
	user, ok := handler.UserInfoFromContext(ctx)
	if !ok || user == nil || user.ID != alice.Subject {
		return thirdparty.GrantKey{}, thirdparty.ErrUnverifiedCaller
	}
	return thirdparty.GrantKey{Owner: alice, Client: registration}, nil
}

// grantStore is mcp-oauth's memory grant store, whose sealed grant is the
// access token itself; calls counts the token lookups.
type grantStore struct {
	thirdparty.GrantStore
	mu    sync.Mutex
	calls int
	err   error
}

func newGrantStore(t *testing.T) *grantStore {
	t.Helper()
	backend := memory.New()
	t.Cleanup(backend.Stop)
	return &grantStore{GrantStore: backend.ThirdPartyGrantStore()}
}

func (s *grantStore) Token(ctx context.Context, key thirdparty.GrantKey) (*oauth2.Token, error) {
	s.mu.Lock()
	s.calls++
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	sealed, err := s.Get(ctx, key)
	if errors.Is(err, thirdparty.ErrGrantNotFound) {
		return nil, &thirdparty.AuthorizationRequiredError{ConnectURL: connectURL(key)}
	}
	if err != nil {
		return nil, err
	}
	return &oauth2.Token{AccessToken: string(sealed)}, nil
}

// TokenRejected deletes key's grant while it still holds accessToken and asks
// with a connect URL, as thirdparty.Grants does.
func (s *grantStore) TokenRejected(ctx context.Context, key thirdparty.GrantKey, accessToken string) error {
	s.mu.Lock()
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if _, err = s.CompareAndDelete(ctx, key, []byte(accessToken)); err != nil {
		return err
	}
	return &thirdparty.AuthorizationRequiredError{ConnectURL: connectURL(key)}
}

func (s *grantStore) has(t *testing.T, key thirdparty.GrantKey) string {
	t.Helper()
	sealed, err := s.Get(context.Background(), key)
	if errors.Is(err, thirdparty.ErrGrantNotFound) {
		return ""
	}
	require.NoError(t, err)
	return string(sealed)
}

func (s *grantStore) save(key thirdparty.GrantKey, token string) {
	if err := s.Save(context.Background(), key, []byte(token), 0); err != nil {
		panic(err)
	}
}

func connectURL(key thirdparty.GrantKey) string {
	return "https://skill-manager.example/connect/github?for=" + key.Owner.Subject
}

var aliceKey = thirdparty.GrantKey{Owner: alice, Client: githubRegistration}

func newGrants(t *testing.T, store *grantStore, fallback *catalog.GitHubGrant) *GitHubGrants {
	t.Helper()
	g, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client", ClientSecretFile: "/secret", App: "skills-app", Fallback: fallback})
	require.NoError(t, err)
	g.runtime.Store(&grantRuntime{caller: subjects{}, grants: store})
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
	store := newGrantStore(t)
	store.save(aliceKey, "ghu-alice")
	g := newGrants(t, store, nil)

	token, err := g.Grant().Token(asPerson(t.Context(), alice.Subject, false))
	require.NoError(t, err)
	require.Equal(t, "ghu-alice", token.Value)
	requireAsked(t, token.Refused(t.Context()))
	require.Empty(t, store.has(t, aliceKey), "the grant GitHub refused is dropped")
}

func TestGrantsAsksWithTheConnectURLWhenNoneIsStored(t *testing.T) {
	_, err := newGrants(t, newGrantStore(t), nil).Grant().Token(asPerson(t.Context(), alice.Subject, false))
	requireAsked(t, err)
}

func TestGrantsRefusesBeforeAnyLookup(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"an agent acting for the person": asPerson(t.Context(), alice.Subject, true),
		"no identity":                    t.Context(),
		"no subject identifier":          asPerson(t.Context(), "mapped-name", false),
	} {
		t.Run(name, func(t *testing.T) {
			store := newGrantStore(t)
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

	store := newGrantStore(t)
	token, err := newGrants(t, store, musterToken("ghu-muster", nil)).Grant().Token(ctx)
	require.NoError(t, err)
	require.Equal(t, "ghu-muster", token.Value)
	requireAsked(t, token.Refused(ctx))

	_, err = newGrants(t, newGrantStore(t), musterToken("", &catalog.ErrGrantRequired{App: "skills-app", Reason: "grant it in muster"})).Grant().Token(ctx)
	requireAsked(t, err)

	_, err = newGrants(t, newGrantStore(t), musterToken("", errors.New("broker unavailable"))).Grant().Token(ctx)
	requireAsked(t, err)

	store = newGrantStore(t)
	store.save(aliceKey, "ghu-alice")
	token, err = newGrants(t, store, musterToken("ghu-muster", nil)).Grant().Token(ctx)
	require.NoError(t, err)
	require.Equal(t, "ghu-alice", token.Value, "skill-manager's own grant comes first")
}

func TestGrantsStoreFailureIsNoAsk(t *testing.T) {
	store := newGrantStore(t)
	store.err = errors.New("sealed record does not open")
	_, err := newGrants(t, store, nil).Grant().Token(asPerson(t.Context(), alice.Subject, false))
	require.EqualError(t, err, "GitHub authorization is unavailable")
}

func TestRefusalStoreFailureIsNoAsk(t *testing.T) {
	store := newGrantStore(t)
	store.save(aliceKey, "ghu-alice")
	person := asPerson(t.Context(), alice.Subject, false)
	token, err := newGrants(t, store, nil).Grant().Token(person)
	require.NoError(t, err)
	store.err = errors.New("storage unavailable")
	require.EqualError(t, token.Refused(person), "GitHub authorization is unavailable")
}

func TestAcceptedRetryWaitsForTheSavedGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newGrantStore(t)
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
		g := newGrants(t, newGrantStore(t), nil)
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
		store := newGrantStore(t)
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
		g.runtime.Store(&grantRuntime{caller: subjects{}, grants: newGrantStore(t)})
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
		_, err := newGrants(t, newGrantStore(t), nil).Grant().Token(asPerson(t.Context(), alice.Subject, false))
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
	srv, err := New(Config{Addr: "127.0.0.1:0", OAuth: &cfg, GitHubGrants: own}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil), quiet())
	require.NoError(t, err)
	t.Cleanup(func() { srv.oauth.shutdown(context.Background()) })

	_, err = own.Grant().Token(handler.ContextWithUserInfo(identity.ContextWith(t.Context(), &identity.Identity{Subject: "alice-sub"}),
		&providers.UserInfo{ID: "alice-sub", Issuer: idp.issuer, TokenSource: providers.TokenSourceTrustedIssuer}))
	grant, ok := errors.AsType[*catalog.ErrGrantRequired](err)
	require.True(t, ok, "%v", err)
	connectURL, err := url.Parse(grant.ConnectURL)
	require.NoError(t, err)
	require.Equal(t, "skill-manager.example", connectURL.Host)
	require.Equal(t, "/connect/github", connectURL.Path)

	for _, path := range []string{"/connect/github", "/connect/github/callback"} {
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://skill-manager.example"+path, nil))
		require.Equal(t, http.StatusBadRequest, recorder.Code, "%s without its link or state is refused, not unauthorized: %s", path, recorder.Body)
	}
}

func TestServerRefusesGitHubGrantsWithoutOAuth(t *testing.T) {
	own, err := NewGitHubGrants(GitHubGrantsConfig{ClientID: "Iv1.client", ClientSecretFile: "/secret"})
	require.NoError(t, err)
	svc := catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{})
	_, err = New(Config{Addr: "127.0.0.1:0", GitHubGrants: own}, api.NewREST(svc, quiet()), api.NewMCPServer(svc, "test", nil), quiet())
	require.Error(t, err)
}

func TestAcceptedRetryWaitsInsteadOfReadingMustersRefusedGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		musterCalls := 0
		fallback := &catalog.GitHubGrant{App: "skills-app", Token: func(context.Context) (catalog.UserToken, error) {
			musterCalls++
			return catalog.UserToken{Value: "ghu-revoked-muster"}, nil
		}}
		store := newGrantStore(t)
		g := newGrants(t, store, fallback)
		person := asPerson(t.Context(), alice.Subject, false)

		token, err := g.Grant().Token(person)
		require.NoError(t, err)
		require.Equal(t, "ghu-revoked-muster", token.Value)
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
		require.Equal(t, 1, musterCalls, "an accepted retry does not read muster's grant")
	})
}

func TestAcceptedRetryAsksAgainWithoutMustersGrantOnceTheWaitPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fallback := &catalog.GitHubGrant{App: "skills-app", Token: func(context.Context) (catalog.UserToken, error) {
			t.Error("an accepted retry does not read muster's grant")
			return catalog.UserToken{Value: "ghu-revoked-muster"}, nil
		}}
		start := time.Now()
		_, err := newGrants(t, newGrantStore(t), fallback).Grant().Token(catalog.ContextWithConnectAccepted(asPerson(t.Context(), alice.Subject, false)))
		requireAsked(t, err)
		require.Equal(t, DefaultGrantWait, time.Since(start))
	})
}

func TestRefusalKeepsTheGrantSavedSince(t *testing.T) {
	store := newGrantStore(t)
	store.save(aliceKey, "ghu-old")
	g := newGrants(t, store, nil)
	person := asPerson(t.Context(), alice.Subject, false)

	token, err := g.Grant().Token(person)
	require.NoError(t, err)
	require.Equal(t, "ghu-old", token.Value)
	store.save(aliceKey, "ghu-new")
	requireAsked(t, token.Refused(person))
	require.Equal(t, "ghu-new", store.has(t, aliceKey), "a refusal of the old token keeps the grant saved since")
}
