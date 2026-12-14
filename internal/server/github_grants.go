package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/oauthconfig"
	"github.com/giantswarm/mcp-oauth/providers"
	"github.com/giantswarm/mcp-oauth/providers/github"
	"github.com/giantswarm/mcp-oauth/security"
	"github.com/giantswarm/mcp-oauth/storage/memory"
	"github.com/giantswarm/mcp-oauth/thirdparty"
	"github.com/giantswarm/mcp-oauth/thirdparty/connect"
	"golang.org/x/oauth2"

	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/identity"
)

// The connect flow's paths on this server's issuer: the connect URL, and the
// redirection endpoint (RFC 6749 section 3.1.2) registered as the GitHub
// App's callback URL.
const (
	ConnectPath     = "/connect/github"
	RedirectionPath = "/connect/github/redirection"
)

// githubRegistration names skill-manager's GitHub App among its third-party
// client registrations (thirdparty.GrantKey.Client).
const githubRegistration = "github"

// resourceName names this server on the connect pages.
const resourceName = "skill-manager"

// DefaultGrantWait bounds how long a call retried after the person accepted
// the connect URL's elicitation waits for the grant. It stays below muster's
// default backend call timeout (30s), so the call returns before muster gives
// up on it.
const DefaultGrantWait = 20 * time.Second

// GitHubGrantsConfig makes skill-manager the OAuth client of its GitHub App:
// it keeps each person's grant and asks for a missing one with its own
// connect URL.
type GitHubGrantsConfig struct {
	// ClientID is the GitHub App's client ID.
	ClientID string
	// ClientSecretFile holds the GitHub App's client secret, read at start.
	ClientSecretFile string
	// App names the App in listings that withheld a private repository.
	App string
	// Fallback is muster's grant of the App, asked when skill-manager holds
	// none, so nobody signs in again on upgrade. Optional.
	Fallback *catalog.GitHubGrant
	// Wait bounds how long a call retried after the person accepted the
	// connect URL's elicitation waits for the grant; DefaultGrantWait when
	// zero, no wait when negative. Keep it below the caller's timeout.
	Wait time.Duration
	// Logger records failures the caller is not shown; nil discards them.
	Logger *slog.Logger
}

func (c GitHubGrantsConfig) validate() error {
	if c.ClientID == "" || c.ClientSecretFile == "" {
		return errors.New("skill-manager's GitHub grants require the GitHub App's client ID and client secret file")
	}
	return nil
}

// GitHubGrants are the people's grants of skill-manager's GitHub App, held by
// skill-manager as its OAuth client. Grant can be handed to the catalog
// before the server is built; New binds it to the server's OAuth runtime.
type GitHubGrants struct {
	config  GitHubGrantsConfig
	log     *slog.Logger
	saved   grantWaiters
	runtime atomic.Pointer[grantRuntime]
}

// grantRuntime is what the grants need of the OAuth runtime: who the caller
// is, their stored grant, a way to drop one GitHub refused and a connect URL
// for them.
type grantRuntime struct {
	server interface {
		SubjectIdentifier(*providers.UserInfo) (providers.SubjectIdentifier, error)
	}
	grants interface {
		Token(context.Context, thirdparty.GrantKey) (*oauth2.Token, error)
	}
	store interface {
		Get(context.Context, thirdparty.GrantKey) ([]byte, error)
		CompareAndDelete(ctx context.Context, key thirdparty.GrantKey, expected []byte) (bool, error)
	}
	flow interface {
		URL(thirdparty.GrantKey) (string, error)
	}
}

// NewGitHubGrants checks config; the grants work once the server is built.
func NewGitHubGrants(config GitHubGrantsConfig) (*GitHubGrants, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}
	if config.Wait == 0 {
		config.Wait = DefaultGrantWait
	}
	log := config.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &GitHubGrants{config: config, log: log}, nil
}

// Grant is the caller's grant as the catalog asks for it.
func (g *GitHubGrants) Grant() catalog.GitHubGrant {
	return catalog.GitHubGrant{App: g.config.App, Token: g.token}
}

// bind builds the grants and the connect flow on o's authorization server,
// serves the connect URL and the redirection endpoint on mux, and stops the
// grant store with o. Grants are kept in memory, so one replica serves both
// the call and the flow.
func (g *GitHubGrants) bind(o *oauthRuntime, issuer string, mux *http.ServeMux) error {
	secret, err := os.ReadFile(g.config.ClientSecretFile)
	if err != nil || strings.TrimSpace(string(secret)) == "" {
		return errors.New("skill-manager's GitHub grants: the GitHub App's client secret file is unreadable or empty")
	}
	base, err := url.Parse(strings.TrimRight(issuer, "/"))
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return errors.New("skill-manager's GitHub grants need an https OAuth issuer: the connect URL is served on it")
	}
	provider, err := github.NewProvider(&github.Config{
		ClientID:     g.config.ClientID,
		ClientSecret: strings.TrimSpace(string(secret)),
		RedirectURL:  base.JoinPath(RedirectionPath).String(),
	})
	if err != nil {
		return fmt.Errorf("GitHub provider: %w", err)
	}
	grantRing, err := oauthconfig.NewThirdPartyGrantKeyRingFromEnv()
	if err != nil {
		return fmt.Errorf("GitHub grant key: %w", err)
	}
	connectRing, err := oauthconfig.NewThirdPartyConnectKeyRingFromEnv()
	if err != nil {
		return fmt.Errorf("GitHub connect key: %w", err)
	}
	auditor := security.NewAuditor(g.log, true)
	flow, err := connect.New(connect.Config{
		URL:          base.JoinPath(ConnectPath),
		ResourceName: resourceName,
		Identity:     o.server,
		KeyRing:      connectRing,
		Auditor:      auditor,
		OnGrantSaved: g.saved.notify,
		Logger:       g.log,
	})
	if err != nil {
		return err
	}
	backend := memory.New(memory.WithLogger(g.log))
	store := backend.ThirdPartyGrantStore()
	grants, err := thirdparty.NewGrants(thirdparty.GrantsConfig{
		Store:               store,
		KeyRing:             grantRing,
		ClientRegistrations: []thirdparty.ClientRegistration{{Name: githubRegistration, Provider: provider, DisplayName: "GitHub"}},
		Auditor:             auditor,
		ConnectURL:          flow.URL,
	})
	if err != nil {
		backend.Stop()
		return err
	}
	cleanup := o.cleanup
	o.cleanup = func(ctx context.Context) error {
		backend.Stop()
		return cleanup(ctx)
	}
	mux.Handle(ConnectPath, flow.Handler(grants))
	mux.Handle(RedirectionPath, flow.RedirectionHandler(grants))
	g.runtime.Store(&grantRuntime{server: o.server, grants: grants, store: store, flow: flow})
	return nil
}

// token is the caller's user token: skill-manager's own grant, then muster's
// during the overlap, else a connect URL to ask with. A call retried after
// the person accepted the connect URL's elicitation reads only the own grant,
// waiting for it, since muster's token is the one that was refused or missing.
// An agent acting for the person is refused before any lookup.
func (g *GitHubGrants) token(ctx context.Context) (catalog.UserToken, error) {
	runtime := g.runtime.Load()
	if runtime == nil {
		return catalog.UserToken{}, errors.New("GitHub authorization is unavailable")
	}
	person, ok := identity.FromContext(ctx)
	if !ok {
		return catalog.UserToken{}, fmt.Errorf("%w: a private skill repository needs your verified platform identity to use your GitHub authorization", catalog.ErrForbidden)
	}
	if person.Delegated {
		return catalog.UserToken{}, fmt.Errorf("%w: a private skill repository is read with your own GitHub grant, which an agent acting for you does not receive", catalog.ErrForbidden)
	}
	user, ok := handler.UserInfoFromContext(ctx)
	if !ok {
		return catalog.UserToken{}, fmt.Errorf("%w: a private skill repository needs your verified platform identity to use your GitHub authorization", catalog.ErrForbidden)
	}
	owner, err := runtime.server.SubjectIdentifier(user)
	if err != nil {
		return catalog.UserToken{}, fmt.Errorf("%w: a private skill repository needs your verified platform identity to use your GitHub authorization", catalog.ErrForbidden)
	}
	key := thirdparty.GrantKey{Owner: owner, Client: githubRegistration}

	accepted := catalog.ConnectAccepted(ctx)
	var saved <-chan struct{}
	if accepted && g.config.Wait > 0 {
		var stop func()
		saved, stop = g.saved.watch(key)
		defer stop()
	}
	token, connectURL, err := g.own(ctx, runtime, key)
	switch {
	case err != nil:
		return catalog.UserToken{}, err
	case token.Value != "":
		return token, nil
	}
	if g.config.Fallback != nil && !accepted {
		token, err := g.config.Fallback.Token(ctx)
		switch _, missing := errors.AsType[*catalog.ErrGrantRequired](err); {
		case err == nil:
			token.Refused = g.reask(runtime, key)
			return token, nil
		case !missing:
			g.log.WarnContext(ctx, "reading muster's GitHub grant failed; asking for skill-manager's own", slog.Any("error", err))
		}
	}
	if saved != nil && g.wait(ctx, saved) {
		token, next, err := g.own(ctx, runtime, key)
		if err != nil || token.Value != "" {
			return token, err
		}
		connectURL = next
	}
	return catalog.UserToken{}, g.ask(connectURL)
}

// own is the caller's stored grant as a user token, or the connect URL to ask
// with when there is none. The sealed grant is read before its token, so the
// grant a refusal drops is the one the token came from or an older one.
func (g *GitHubGrants) own(ctx context.Context, runtime *grantRuntime, key thirdparty.GrantKey) (catalog.UserToken, string, error) {
	sealed, err := runtime.store.Get(ctx, key)
	if err != nil && !errors.Is(err, thirdparty.ErrGrantNotFound) {
		g.log.WarnContext(ctx, "reading the GitHub grant failed", slog.Any("error", err))
		return catalog.UserToken{}, "", errors.New("GitHub authorization is unavailable")
	}
	token, err := runtime.grants.Token(ctx, key)
	if err == nil {
		return catalog.UserToken{Value: token.AccessToken, Refused: g.discard(runtime, key, sealed)}, "", nil
	}
	if required, missing := errors.AsType[*thirdparty.AuthorizationRequiredError](err); missing {
		return catalog.UserToken{}, required.ConnectURL, nil
	}
	g.log.WarnContext(ctx, "reading the GitHub grant failed", slog.Any("error", err))
	return catalog.UserToken{}, "", errors.New("GitHub authorization is unavailable")
}

// discard is the answer to GitHub refusing the stored grant's access token
// (401, RFC 6750 section 3.1 invalid_token): the grant is dropped while the
// store still holds sealed, so a call retried after the person accepted the
// new connect URL waits for the new grant instead of reading the refused one
// again, and a grant saved since is kept.
func (g *GitHubGrants) discard(runtime *grantRuntime, key thirdparty.GrantKey, sealed []byte) func(context.Context) error {
	reask := g.reask(runtime, key)
	return func(ctx context.Context) error {
		if sealed != nil {
			if _, err := runtime.store.CompareAndDelete(ctx, key, sealed); err != nil {
				g.log.WarnContext(ctx, "dropping the GitHub grant GitHub refused failed", slog.Any("error", err))
			}
		}
		return reask(ctx)
	}
}

// reask is the answer to GitHub refusing a token: a new connect URL for key.
func (g *GitHubGrants) reask(runtime *grantRuntime, key thirdparty.GrantKey) func(context.Context) error {
	return func(ctx context.Context) error {
		connectURL, err := runtime.flow.URL(key)
		if err != nil {
			g.log.WarnContext(ctx, "building the GitHub connect URL failed", slog.Any("error", err))
			return errors.New("GitHub authorization is unavailable")
		}
		return g.ask(connectURL)
	}
}

// wait blocks until the grant is saved, the call ends or the wait bound
// passes, and reports whether it was saved.
func (g *GitHubGrants) wait(ctx context.Context, saved <-chan struct{}) bool {
	timer := time.NewTimer(g.config.Wait)
	defer timer.Stop()
	select {
	case <-saved:
		return true
	case <-ctx.Done():
	case <-timer.C:
	}
	return false
}

// ask is the refusal that asks the person to connect GitHub at connectURL.
func (g *GitHubGrants) ask(connectURL string) error {
	return &catalog.ErrGrantRequired{
		App:        g.config.App,
		Reason:     "this private skill repository is read with your GitHub authorization of skill-manager: connect GitHub at the link you are shown, then call again",
		ConnectURL: connectURL,
	}
}

// grantWaiters wakes the calls waiting for a grant once the connect flow
// saved it. It reaches calls on this replica only, which holds the grant
// store too.
type grantWaiters struct {
	mu      sync.Mutex
	waiting map[thirdparty.GrantKey]map[chan struct{}]struct{}
}

// watch registers a wait for key's grant; stop ends it.
func (w *grantWaiters) watch(key thirdparty.GrantKey) (saved <-chan struct{}, stop func()) {
	ch := make(chan struct{})
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.waiting == nil {
		w.waiting = map[thirdparty.GrantKey]map[chan struct{}]struct{}{}
	}
	if w.waiting[key] == nil {
		w.waiting[key] = map[chan struct{}]struct{}{}
	}
	w.waiting[key][ch] = struct{}{}
	return ch, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if _, open := w.waiting[key][ch]; open {
			delete(w.waiting[key], ch)
			if len(w.waiting[key]) == 0 {
				delete(w.waiting, key)
			}
		}
	}
}

// notify is connect.Config.OnGrantSaved: it wakes every call waiting for
// key's grant.
func (w *grantWaiters) notify(_ context.Context, key thirdparty.GrantKey) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ch := range w.waiting[key] {
		close(ch)
	}
	delete(w.waiting, key)
}
