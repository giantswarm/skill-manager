package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/giantswarm/mcp-oauth/oauthconfig"
	"github.com/giantswarm/mcp-oauth/thirdparty"
	"golang.org/x/oauth2"

	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/skills"
)

// githubRegistration names skill-manager's GitHub App among its third-party
// client registrations (thirdparty.GrantKey.Client). The connect flow serves
// it at <issuer>/connect/github, with its redirection endpoint, the App's
// callback URL, at <issuer>/connect/github/callback.
var githubRegistration = skills.GitHub.Name

// resourceName names this server on the connect pages.
const resourceName = "skill-manager"

// DefaultGrantWait bounds how long a call retried after the user accepted
// the connect URL's elicitation waits for the grant. It stays below muster's
// default backend call timeout (30s), so the call returns before muster gives
// up on it.
const DefaultGrantWait = 20 * time.Second

// GitHubGrantsConfig makes skill-manager the OAuth client of its GitHub App:
// it keeps each user's grant and asks for a missing one with its own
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
	Fallback *catalog.Grant
	// Wait bounds how long a call retried after the user accepted the
	// connect URL's elicitation waits for the grant; DefaultGrantWait when
	// zero, no wait when negative. Keep it below the caller's timeout.
	Wait time.Duration
	// Logger records failures the user is not shown; nil discards them.
	Logger *slog.Logger
}

func (c GitHubGrantsConfig) validate() error {
	if c.ClientID == "" || c.ClientSecretFile == "" {
		return errors.New("skill-manager's GitHub grants require the GitHub App's client ID and client secret file")
	}
	return nil
}

// GitLabGrantsConfig makes skill-manager the OAuth client of an application
// registered at a GitLab host.
type GitLabGrantsConfig struct {
	// Host is the GitLab host. Its name is the registration's: the connect
	// flow is served at <issuer>/connect/<name>, and the application's
	// callback URL is <issuer>/connect/<name>/callback.
	Host *skills.GitLab
	// ClientID is the application's ID.
	ClientID string
	// ClientSecretFile holds the application's secret, read at start.
	ClientSecretFile string
	// HTTPClient reaches the host's authorization server; nil trusts the
	// system's certificate authorities.
	HTTPClient *http.Client
	// Wait and Logger are GitHubGrantsConfig's.
	Wait   time.Duration
	Logger *slog.Logger
}

// Grants are the users' grants at one Git host, held by skill-manager as an
// OAuth client there. Grant can be handed to the catalog before the server is
// built; New binds it to the server's OAuth runtime.
type Grants struct {
	host skills.Host
	// app names the grant in listings that withheld a private repository.
	app string
	// needs says what the grant is asked for.
	needs    string
	client   func() (oauthconfig.ThirdPartyClient, error)
	fallback *catalog.Grant
	maxWait  time.Duration
	log      *slog.Logger
	saved    grantWaiters
	runtime  atomic.Pointer[grantRuntime]
}

// grantRuntime is what the grants need of the OAuth runtime: who the user
// is, their stored grant, and the answer to the host refusing one of their
// tokens.
type grantRuntime struct {
	keys interface {
		UserGrantKey(context.Context, string) (thirdparty.GrantKey, error)
	}
	grants interface {
		Token(context.Context, thirdparty.GrantKey) (*oauth2.Token, error)
		TokenRejected(ctx context.Context, key thirdparty.GrantKey, accessToken string) error
	}
}

// NewGitHubGrants checks config; the grants work once the server is built.
func NewGitHubGrants(config GitHubGrantsConfig) (*Grants, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}
	g := grantsAt(skills.GitHub, config.Wait, config.Logger)
	g.app, g.fallback = config.App, config.Fallback
	g.needs = "this private skill repository is read with your GitHub authorization of skill-manager: connect GitHub at the link you are shown, then call again"
	g.client = func() (oauthconfig.ThirdPartyClient, error) {
		return oauthconfig.NewGitHubAppClient(oauthconfig.GitHubAppClientSettings{
			Name: githubRegistration, ClientID: config.ClientID, ClientSecretFile: config.ClientSecretFile,
		})
	}
	return g, nil
}

// NewGitLabGrants checks config; the grants work once the server is built.
func NewGitLabGrants(config GitLabGrantsConfig) (*Grants, error) {
	if config.Host == nil || config.ClientID == "" || config.ClientSecretFile == "" {
		return nil, errors.New("skill-manager's GitLab grants require the host, and the client ID and client secret file of its OAuth application")
	}
	host := config.Host.Host()
	g := grantsAt(host, config.Wait, config.Logger)
	g.app = host.Name
	// The same is asked for a project that does not exist: it must not say
	// that there is one.
	g.needs = fmt.Sprintf("a project that is not public is read with your own %s authorization of skill-manager: connect it at the link you are shown, then call again", host.DisplayName)
	g.client = func() (oauthconfig.ThirdPartyClient, error) {
		return oauthconfig.NewGitLabClient(oauthconfig.GitLabClientSettings{
			Name: host.Name, DisplayName: host.DisplayName, URL: config.Host.URL(),
			ClientID: config.ClientID, ClientSecretFile: config.ClientSecretFile, HTTPClient: config.HTTPClient,
		})
	}
	return g, nil
}

func grantsAt(host skills.Host, wait time.Duration, log *slog.Logger) *Grants {
	if wait == 0 {
		wait = DefaultGrantWait
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Grants{host: host, maxWait: wait, log: log.With("host", host.Name)}
}

// Host is the Git host of the grants.
func (g *Grants) Host() skills.Host { return g.host }

// Grant is the user's grant as the catalog asks for it.
func (g *Grants) Grant() catalog.Grant {
	return catalog.Grant{App: g.app, Token: g.token}
}

// bindGrants registers each of list as a third-party client of o, which
// serves their connect URLs and redirection endpoints on mux. Grants are kept
// in the storage of o's tokens, so they survive a restart with Valkey storage.
func bindGrants(o *oauthRuntime, mux *http.ServeMux, list []*Grants) error {
	clients := make([]oauthconfig.ThirdPartyClient, len(list))
	byClient := make(map[string]*Grants, len(list))
	for i, g := range list {
		client, err := g.client()
		if err != nil {
			return fmt.Errorf("skill-manager's %s grants: %w", g.host.DisplayName, err)
		}
		if byClient[client.Name] != nil {
			return fmt.Errorf("skill-manager's grants: two Git hosts are named %q", client.Name)
		}
		clients[i], byClient[client.Name] = client, g
	}
	grants, err := o.runtime.RegisterThirdPartyGrants(mux, oauthconfig.ThirdPartyGrantsSettings{
		ResourceName: resourceName,
		Clients:      clients,
		OnGrantSaved: func(ctx context.Context, key thirdparty.GrantKey) {
			if g := byClient[key.Client]; g != nil {
				g.saved.notify(ctx, key)
			}
		},
	})
	if err != nil {
		return fmt.Errorf("skill-manager's grants: %w", err)
	}
	for _, g := range list {
		g.runtime.Store(&grantRuntime{keys: o.runtime, grants: grants})
	}
	return nil
}

// token is the user's access token: skill-manager's own grant, then muster's
// during the overlap, else a connect URL to ask with. A call retried after
// the user accepted the connect URL's elicitation reads only the own grant,
// waiting for it, since muster's token is the one that was refused or missing.
// An agent acting for the user is refused before any lookup.
func (g *Grants) token(ctx context.Context) (catalog.UserAccessToken, error) {
	runtime := g.runtime.Load()
	if runtime == nil {
		return catalog.UserAccessToken{}, g.unavailable()
	}
	key, err := runtime.keys.UserGrantKey(ctx, g.host.Name)
	if errors.Is(err, thirdparty.ErrDelegatedCaller) {
		return catalog.UserAccessToken{}, fmt.Errorf("%w: a private skill repository is read with your own %s grant, which an agent acting for you does not receive", catalog.ErrForbidden, g.host.DisplayName)
	}
	if err != nil {
		return catalog.UserAccessToken{}, fmt.Errorf("%w: a private skill repository needs your verified platform identity to use your %s authorization", catalog.ErrForbidden, g.host.DisplayName)
	}

	accepted := catalog.ConnectAccepted(ctx, g.host.Name)
	var saved <-chan struct{}
	if accepted && g.maxWait > 0 {
		var stop func()
		saved, stop = g.saved.watch(key)
		defer stop()
	}
	token, connectURL, err := g.own(ctx, runtime, key)
	switch {
	case err != nil:
		return catalog.UserAccessToken{}, err
	case token.Value != "":
		return token, nil
	}
	if g.fallback != nil && !accepted {
		token, err := g.fallback.Token(ctx)
		switch _, missing := errors.AsType[*catalog.ErrGrantRequired](err); {
		case err == nil:
			token.Refused = g.rejected(runtime, key, token.Value)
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
	return catalog.UserAccessToken{}, g.ask(connectURL)
}

// own is the user's stored grant as a user access token, or the connect URL to ask
// with when there is none.
func (g *Grants) own(ctx context.Context, runtime *grantRuntime, key thirdparty.GrantKey) (catalog.UserAccessToken, string, error) {
	token, err := runtime.grants.Token(ctx, key)
	if err == nil {
		return catalog.UserAccessToken{Value: token.AccessToken, Refused: g.rejected(runtime, key, token.AccessToken)}, "", nil
	}
	if required, missing := errors.AsType[*thirdparty.AuthorizationRequiredError](err); missing {
		return catalog.UserAccessToken{}, required.ConnectURL, nil
	}
	g.log.WarnContext(ctx, "reading the grant failed", slog.Any("error", err))
	return catalog.UserAccessToken{}, "", g.unavailable()
}

// rejected is the answer to the host refusing accessToken (401, RFC 6750
// section 3.1 invalid_token), the stored grant's or muster's: the stored grant
// is dropped while it still holds that token, so a call retried after the
// user accepted the new connect URL waits for the new grant instead of
// reading the refused one again, and a grant saved since is kept.
func (g *Grants) rejected(runtime *grantRuntime, key thirdparty.GrantKey, accessToken string) func(context.Context) error {
	return func(ctx context.Context) error {
		err := runtime.grants.TokenRejected(ctx, key, accessToken)
		if required, ok := errors.AsType[*thirdparty.AuthorizationRequiredError](err); ok {
			return g.ask(required.ConnectURL)
		}
		g.log.WarnContext(ctx, "answering the refusal of a token failed", slog.Any("error", err))
		return g.unavailable()
	}
}

// wait blocks until the grant is saved, the call ends or the wait bound
// passes, and reports whether it was saved.
func (g *Grants) wait(ctx context.Context, saved <-chan struct{}) bool {
	timer := time.NewTimer(g.maxWait)
	defer timer.Stop()
	select {
	case <-saved:
		return true
	case <-ctx.Done():
	case <-timer.C:
	}
	return false
}

// unavailable is a grant that could not be read; the log says why.
func (g *Grants) unavailable() error {
	return fmt.Errorf("%s authorization is unavailable", g.host.DisplayName)
}

// ask is the refusal that asks the user to connect the host at connectURL.
func (g *Grants) ask(connectURL string) error {
	return &catalog.ErrGrantRequired{
		App:        g.app,
		Reason:     g.needs,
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

// notify is oauthconfig.ThirdPartyGrantsSettings.OnGrantSaved: it wakes every call waiting for
// key's grant.
func (w *grantWaiters) notify(_ context.Context, key thirdparty.GrantKey) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ch := range w.waiting[key] {
		close(ch)
	}
	delete(w.waiting, key)
}
