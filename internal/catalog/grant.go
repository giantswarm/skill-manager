package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/giantswarm/skill-manager/internal/skills"
)

// ErrGrantRequired is a call that needs the user's own view of a private
// repository while they have not granted skill-manager theirs. With
// ConnectURL the user connects the Git host to skill-manager there, and the
// MCP answer is a URL elicitation; without it the grant is muster's, and the
// answer names App so muster turns it into the App's sign-in.
type ErrGrantRequired struct {
	// Host is the Git host's configured name; the service sets it.
	Host string
	// App is the provider App, by muster's name for it; a GitLab host's name.
	App string
	// Reason says what the grant is for.
	Reason string
	// ConnectURL is skill-manager's own connect link for the user, bound to
	// them: only an MCP URL elicitation may carry it, never a tool result.
	ConnectURL string
}

func (e *ErrGrantRequired) Error() string { return e.Reason }

// Grant is the user's grant at a Git host, of skill-manager's GitHub App or
// of its OAuth application on a GitLab host, fetched for one call only when a
// private repository needs it.
type Grant struct {
	// App is the App's name in grant_required answers and listings: the
	// token exchange audience, or the GitLab host's name.
	App string
	// Token is the user's access token of the App; a missing grant is
	// *ErrGrantRequired.
	Token func(context.Context) (UserAccessToken, error)
}

// UserAccessToken is the user's access token at a Git host.
type UserAccessToken struct {
	Value string
	// Refused is the error a call fails with when the host refuses Value; nil
	// asks for the grant again in muster.
	Refused func(context.Context) error
}

// hostGrant is the grant at one Git host.
type hostGrant struct {
	Grant
	host skills.Host
}

// WithGitHubGrant lets GitHub decide, as the user, about a private
// repository: their access token is fetched and GitHub asked whether it can
// read the repository.
func (s *Service) WithGitHubGrant(grant Grant) *Service { return s.WithGrant(skills.GitHub, grant) }

// WithGrant sets the grant at host. On a GitLab host, the user's own access
// token reads the projects the public cannot read.
func (s *Service) WithGrant(host skills.Host, grant Grant) *Service {
	s.grants = slices.DeleteFunc(s.grants, func(g hostGrant) bool { return g.host.Name == host.Name })
	s.grants = append(s.grants, hostGrant{Grant: grant, host: host})
	return s
}

// GrantHosts are the hosts users can be asked to connect.
func (s *Service) GrantHosts() []skills.Host {
	out := make([]skills.Host, len(s.grants))
	for i, g := range s.grants {
		out[i] = g.host
	}
	return out
}

// GrantHint names the provider App whose grant would show what a listing
// withheld.
type GrantHint struct {
	App string `json:"app"`
}

// Withheld is what a listing left out: private repositories the user cannot
// read, or cannot read yet, counted without their URLs.
type Withheld struct {
	// Partial is set when anything was withheld.
	Partial bool `json:"partial,omitempty"`
	// Withheld is how many repositories were left out.
	Withheld int `json:"withheld,omitempty"`
	// GrantRequired names the App to grant when a missing grant withheld
	// any of them.
	GrantRequired *GrantHint `json:"grantRequired,omitempty"`
	// Note says the same in plain words.
	Note string `json:"note,omitempty"`
}

const (
	noteGrant    = "Connect GitHub to see private skills."
	noteWithheld = "Some private skill sources are not shown: you cannot read them on GitHub."
)

// withheldOf counts the repositories a listing left out. A missing grant is
// named before a refusal: the user can do something about it.
func withheldOf(entries []*withheldEntry) Withheld {
	var (
		w        Withheld
		connect  []string
		refusing []string
	)
	for _, e := range entries {
		if e == nil {
			continue
		}
		w.Partial = true
		w.Withheld++
		if e.grant == nil {
			refusing = appendNew(refusing, e.host)
			continue
		}
		if w.GrantRequired == nil {
			w.GrantRequired = &GrantHint{App: e.grant.App}
		}
		connect = appendNew(connect, e.host)
	}
	switch {
	case len(connect) > 0:
		w.Note = fmt.Sprintf("Connect %s to see private skills.", strings.Join(connect, " and "))
	case w.Partial:
		w.Note = fmt.Sprintf("Some private skill sources are not shown: you cannot read them on %s.", strings.Join(refusing, " or "))
	}
	return w
}

func appendNew(list []string, value string) []string {
	if slices.Contains(list, value) {
		return list
	}
	return append(list, value)
}

// lazyGrant fetches the user's access token at one host at most once per
// call, and only when a private repository asks for it.
type lazyGrant struct {
	hostGrant
	once  sync.Once
	token UserAccessToken
	err   error
}

// callGrants are one call's grants, by host.
type callGrants map[string]*lazyGrant

func (s *Service) callGrants() callGrants {
	out := make(callGrants, len(s.grants))
	for _, g := range s.grants {
		out[g.host.Name] = &lazyGrant{hostGrant: g}
	}
	return out
}

func (l *lazyGrant) get(ctx context.Context) (UserAccessToken, error) {
	l.once.Do(func() {
		l.token, l.err = l.Token(ctx)
		l.err = l.atHost(l.err)
	})
	return l.token, l.err
}

// atHost names the host in a missing grant.
func (l *lazyGrant) atHost(err error) error {
	required, ok := errors.AsType[*ErrGrantRequired](err)
	if !ok {
		return err
	}
	named := *required
	named.Host = l.host.Name
	return &named
}

// RequireGrant is the missing grant of app (GrantHint.App) as an error, for a
// caller that asks the user for what a listing withheld; nil when they have
// granted it.
func (s *Service) RequireGrant(ctx context.Context, app string) error {
	for _, grant := range s.callGrants() {
		if grant.App != app {
			continue
		}
		if _, err := grant.get(ctx); err != nil {
			return err
		}
	}
	return nil
}

// open decides whether the user may read repoURL. A public repository is
// readable without asking anyone. For a private one, with a grant configured
// at its host, the host decides as the user: their access token is fetched
// (grants) and the host asked whether it reads the repository. The Access is
// what the user's own token reads, a GitLab project the public cannot read;
// it is nil for a repository read with the credential every user shares.
func (s *Service) open(ctx context.Context, repoURL string, grants callGrants) (*skills.Access, error) {
	err := s.pinner.RequireReadable(ctx, repoURL)
	if !errors.Is(err, skills.ErrNotReadable) {
		return nil, err
	}
	grant := grants[s.skills.Host(repoURL).Name]
	if grant == nil {
		return nil, err
	}
	token, err := grant.get(ctx)
	if err != nil {
		return nil, err
	}
	access, err := s.skills.Open(ctx, repoURL, token.Value)
	if access == nil && err == nil {
		err = s.pinner.RequireReadableAs(ctx, repoURL, token.Value)
	}
	if errors.Is(err, skills.ErrUserAccessTokenRefused) {
		if token.Refused != nil {
			return nil, grant.atHost(token.Refused(ctx))
		}
		return nil, &ErrGrantRequired{Host: grant.host.Name, App: grant.App, Reason: fmt.Sprintf("GitHub refused your grant of the GitHub App %s: grant it again in muster (core_auth_login app=%s), then call again", grant.App, grant.App)}
	}
	return access, err
}

type connectAcceptedKey struct{}

// ContextWithConnectAccepted marks a call retried after the user agreed to
// open the connect URL of host it was answered with: a missing grant there is
// waited for before the call asks again.
func ContextWithConnectAccepted(ctx context.Context, host string) context.Context {
	return context.WithValue(ctx, connectAcceptedKey{}, host)
}

// ConnectAccepted reports whether ctx is such a retried call for host.
func ConnectAccepted(ctx context.Context, host string) bool {
	accepted, ok := ctx.Value(connectAcceptedKey{}).(string)
	return ok && accepted == host
}
