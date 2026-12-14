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
// redirection endpoint registered as the GitHub App's callback URL.
const (
	ConnectPath     = "/connect/github"
	RedirectionPath = "/connect/github/redirection"
)

// githubRegistration names skill-manager's GitHub App among its third-party
// client registrations (thirdparty.GrantKey.Client).
const githubRegistration = "github"

// resourceName names this server on the connect pages.
const resourceName = "skill-manager"

// DefaultGrantWait bounds how long a retried call waits for the person to
// finish connecting GitHub.
const DefaultGrantWait = 30 * time.Second

// GitHubGrantConfig makes skill-manager the OAuth client of its own GitHub
// App: it keeps each person's grant and asks for a missing one with its own
// connect URL.
type GitHubGrantConfig struct {
	// ClientID is the GitHub App's client ID.
	ClientID string
	// ClientSecretFile holds the GitHub App's client secret, read at start.
	ClientSecretFile string
	// App names the App in listings that withheld a private repository.
	App string
	// Fallback is muster's grant of the App, asked when skill-manager holds
	// none, so nobody signs in again on upgrade. Optional.
	Fallback *catalog.GitHubGrant
	// Wait bounds how long a call retried after the person agreed to open
	// the connect URL waits for the grant; DefaultGrantWait when zero.
	Wait time.Duration
	// Logger records failures the caller is not shown; nil discards them.
	Logger *slog.Logger
}

func (c GitHubGrantConfig) validate() error {
	if c.ClientID == "" || c.ClientSecretFile == "" {
		return errors.New("skill-manager's own GitHub grant requires the GitHub App's client ID and client secret file")
	}
	return nil
}

// OwnGitHubGrant is the person's grant of skill-manager's GitHub App, held by
// skill-manager. Grant can be handed to the catalog before the server is
// built; New binds it to the server's OAuth runtime.
type OwnGitHubGrant struct {
	config  GitHubGrantConfig
	log     *slog.Logger
	saved   grantWaiters
	runtime atomic.Pointer[grantRuntime]
}

// grantRuntime is what the grant needs of the OAuth runtime: who the caller
// is, their stored grant and a connect URL for them.
type grantRuntime struct {
	server interface {
		SubjectIdentifier(*providers.UserInfo) (providers.SubjectIdentifier, error)
	}
	grants interface {
		Token(context.Context, thirdparty.GrantKey) (*oauth2.Token, error)
	}
	flow interface {
		URL(thirdparty.GrantKey) (string, error)
	}
}

// NewOwnGitHubGrant checks config; the grant works once the server is built.
func NewOwnGitHubGrant(config GitHubGrantConfig) (*OwnGitHubGrant, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}
	if config.Wait <= 0 {
		config.Wait = DefaultGrantWait
	}
	log := config.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &OwnGitHubGrant{config: config, log: log}, nil
}

// Grant is the grant as the catalog asks for it.
func (g *OwnGitHubGrant) Grant() catalog.GitHubGrant {
	return catalog.GitHubGrant{App: g.config.App, Token: g.token}
}

// bind builds the grants and the connect flow on o's authorization server
// and serves the connect URL and the redirection endpoint on mux. Grants are
// kept in memory, so one replica serves both the call and the flow.
func (g *OwnGitHubGrant) bind(o *oauthRuntime, issuer string, mux *http.ServeMux) error {
	secret, err := os.ReadFile(g.config.ClientSecretFile)
	if err != nil || strings.TrimSpace(string(secret)) == "" {
		return errors.New("skill-manager's own GitHub grant: the GitHub App's client secret file is unreadable or empty")
	}
	base, err := url.Parse(strings.TrimRight(issuer, "/"))
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return errors.New("skill-manager's own GitHub grant needs an https OAuth issuer: the connect URL is served on it")
	}
	connectURL := base.JoinPath(ConnectPath)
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
		URL:          connectURL,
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
	grants, err := thirdparty.NewGrants(thirdparty.GrantsConfig{
		Store:               memory.New(memory.WithLogger(g.log)).ThirdPartyGrantStore(),
		KeyRing:             grantRing,
		ClientRegistrations: []thirdparty.ClientRegistration{{Name: githubRegistration, Provider: provider, DisplayName: "GitHub"}},
		Auditor:             auditor,
		ConnectURL:          flow.URL,
	})
	if err != nil {
		return err
	}
	mux.Handle(ConnectPath, flow.Handler(grants))
	mux.Handle(RedirectionPath, flow.RedirectionHandler(grants))
	g.runtime.Store(&grantRuntime{server: o.server, grants: grants, flow: flow})
	return nil
}

// token is the caller's user token: skill-manager's own grant, then muster's
// during the overlap, else a connect URL to ask with. A call retried after
// the person agreed to open that URL waits for the grant first. An agent
// acting for the person is refused before any lookup.
func (g *OwnGitHubGrant) token(ctx context.Context) (catalog.UserToken, error) {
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
	refused := func(ctx context.Context) error { return g.ask(runtime, key) }

	var saved <-chan struct{}
	if catalog.ConnectAccepted(ctx) {
		var stop func()
		saved, stop = g.saved.watch(key)
		defer stop()
	}
	value, err := g.own(ctx, runtime, key)
	if err == nil || !errors.Is(err, errAuthorizationRequired) {
		return catalog.UserToken{Value: value, Refused: refused}, err
	}
	if g.config.Fallback != nil {
		token, err := g.config.Fallback.Token(ctx)
		if _, missing := errors.AsType[*catalog.ErrGrantRequired](err); !missing {
			token.Refused = refused
			return token, err
		}
	}
	if saved != nil && g.wait(ctx, saved) {
		if value, err = g.own(ctx, runtime, key); err == nil {
			return catalog.UserToken{Value: value, Refused: refused}, nil
		}
	}
	return catalog.UserToken{}, g.ask(runtime, key)
}

var errAuthorizationRequired = errors.New("no GitHub grant")

// own is the access token of the stored grant, errAuthorizationRequired
// when there is none.
func (g *OwnGitHubGrant) own(ctx context.Context, runtime *grantRuntime, key thirdparty.GrantKey) (string, error) {
	token, err := runtime.grants.Token(ctx, key)
	if err == nil {
		return token.AccessToken, nil
	}
	if _, missing := errors.AsType[*thirdparty.AuthorizationRequiredError](err); missing {
		return "", errAuthorizationRequired
	}
	g.log.WarnContext(ctx, "reading the GitHub grant failed", slog.Any("error", err))
	return "", errors.New("GitHub authorization is unavailable")
}

// wait blocks until the grant is saved, the call ends or the wait bound
// passes, and reports whether it was saved.
func (g *OwnGitHubGrant) wait(ctx context.Context, saved <-chan struct{}) bool {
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

// ask is the refusal that asks the person to connect GitHub: a new connect
// URL for key.
func (g *OwnGitHubGrant) ask(runtime *grantRuntime, key thirdparty.GrantKey) error {
	connectURL, err := runtime.flow.URL(key)
	if err != nil {
		g.log.Warn("building the GitHub connect URL failed", slog.Any("error", err))
		return errors.New("GitHub authorization is unavailable")
	}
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
