package catalog

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/giantswarm/skill-manager/internal/skills"
)

// ErrGrantRequired is a call that needs the user's GitHub view of a private
// repository while they have not granted the GitHub App. With ConnectURL the
// user connects GitHub to skill-manager there, and the MCP answer is a URL
// elicitation; without it the grant is muster's, and the answer names App so
// muster turns it into the App's sign-in.
type ErrGrantRequired struct {
	// App is the provider App, by muster's name for it.
	App string
	// Reason says what the grant is for.
	Reason string
	// ConnectURL is skill-manager's own connect link for the user, bound to
	// them: only an MCP URL elicitation may carry it, never a tool result.
	ConnectURL string
}

func (e *ErrGrantRequired) Error() string { return e.Reason }

// GitHubGrant is the user's grant of skill-manager's GitHub App, fetched
// for one call only when a private repository needs it.
type GitHubGrant struct {
	// App is the App's name in grant_required answers and listings: the
	// token exchange audience.
	App string
	// Token is the user's access token of the App; a missing grant is
	// *ErrGrantRequired.
	Token func(context.Context) (UserAccessToken, error)
}

// UserAccessToken is the user's access token of the GitHub App.
type UserAccessToken struct {
	Value string
	// Refused is the error a call fails with when GitHub refuses Value; nil
	// asks for the grant again in muster.
	Refused func(context.Context) error
}

// WithGitHubGrant lets GitHub decide, as the user, about a private
// repository: their access token is fetched and GitHub asked whether it can
// read the repository.
func (s *Service) WithGitHubGrant(grant GitHubGrant) *Service {
	s.gitHubGrant = &grant
	return s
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

// withhold counts one repository left out; grant is the App whose missing
// grant left it out, nil when the user cannot read it anyway.
func (w *Withheld) withhold(grant *ErrGrantRequired) {
	w.Partial = true
	w.Withheld++
	if grant != nil && w.GrantRequired == nil {
		w.GrantRequired = &GrantHint{App: grant.App}
	}
	w.Note = noteWithheld
	if w.GrantRequired != nil {
		w.Note = noteGrant
	}
}

// lazyGrant fetches the user's access token at most once per call, and only
// when a private repository asks for it.
type lazyGrant struct {
	fetch func(context.Context) (UserAccessToken, error)
	once  sync.Once
	token UserAccessToken
	err   error
}

func (s *Service) lazyGrant() *lazyGrant {
	if s.gitHubGrant == nil {
		return nil
	}
	return &lazyGrant{fetch: s.gitHubGrant.Token}
}

func (l *lazyGrant) get(ctx context.Context) (UserAccessToken, error) {
	l.once.Do(func() { l.token, l.err = l.fetch(ctx) })
	return l.token, l.err
}

// requireReadable decides whether the user may read repoURL. A public
// repository is readable without asking anyone; for a private one, with a
// grant configured, GitHub decides as the user: their access token is
// fetched (grant) and GitHub asked whether it reads the repository.
func (s *Service) requireReadable(ctx context.Context, repoURL string, grant *lazyGrant) error {
	err := s.pinner.RequireReadable(ctx, repoURL)
	if grant == nil || !errors.Is(err, skills.ErrNotReadable) {
		return err
	}
	token, err := grant.get(ctx)
	if err != nil {
		return err
	}
	err = s.pinner.RequireReadableAs(ctx, repoURL, token.Value)
	if errors.Is(err, skills.ErrUserAccessTokenRefused) {
		if token.Refused != nil {
			return token.Refused(ctx)
		}
		app := s.gitHubGrant.App
		return &ErrGrantRequired{App: app, Reason: fmt.Sprintf("GitHub refused your grant of the GitHub App %s: grant it again in muster (core_auth_login app=%s), then call again", app, app)}
	}
	return err
}

type connectAcceptedKey struct{}

// ContextWithConnectAccepted marks a call retried after the user agreed to
// open the connect URL it was answered with: a missing grant is waited for
// before the call asks again.
func ContextWithConnectAccepted(ctx context.Context) context.Context {
	return context.WithValue(ctx, connectAcceptedKey{}, true)
}

// ConnectAccepted reports whether ctx is such a retried call.
func ConnectAccepted(ctx context.Context) bool {
	accepted, _ := ctx.Value(connectAcceptedKey{}).(bool)
	return accepted
}
