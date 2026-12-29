package skills

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"
)

// Access reads one private project of a GitLab host with the token of the
// user who opened it. It lives for one call: opening it proved that GitLab
// lets them read the repository now. What it reads is cached by commit and
// answered only through another user's own Access.
type Access struct {
	d     *Discoverer
	forge forge
	repo  gitRepo
	meta  repoMeta
	// user tells the reads of one user from another's, without the token.
	user string
}

// openedEntry is a private project's listing at a commit: immutable, unless
// it is truncated, which is read again once it expires.
type openedEntry struct {
	repo    Repository
	expires time.Time
}

// Host is the configured Git host repoURL is on; the zero Host for none.
func (d *Discoverer) Host(repoURL string) Host {
	r, err := d.hosts.find(repoURL)
	if err != nil {
		return Host{}
	}
	return r.host.Host
}

// CloneURL is the URL git clones repoURL at. GitLab serves a clone only under
// <project>.git and redirects from the URL without it, which an agent whose
// egress is limited to the repository's path cannot follow. A github.com URL
// stays as given.
func (d *Discoverer) CloneURL(repoURL string) string {
	r, err := d.hosts.find(repoURL)
	if err != nil || r.host.gitlab == nil {
		return repoURL
	}
	return r.url() + ".git"
}

// Open is the user's access to repoURL, a project of a GitLab host the public
// cannot read, with their access token. It is ErrNotFound when the project
// does not exist or they cannot read it, and ErrUserAccessTokenRefused when
// GitLab does not accept the token. It is nil for a github.com repository,
// which the shared credential reads once GitHub confirms the user may
// (Resolver.RequireReadableAs).
func (d *Discoverer) Open(ctx context.Context, repoURL, userAccessToken string) (*Access, error) {
	r, err := d.hosts.find(repoURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnresolvable, err)
	}
	if r.host.gitlab == nil {
		return nil, nil
	}
	f, meta, err := r.host.gitlab.open(ctx, r, userAccessToken)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(userAccessToken))
	return &Access{d: d, forge: f, repo: r, meta: meta, user: hex.EncodeToString(sum[:])}, nil
}

// holds refuses a repository other than the opened one.
func (a *Access) holds(repoURL string) error {
	r, err := a.d.hosts.find(repoURL)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnresolvable, err)
	}
	if r.key() != a.repo.key() {
		return fmt.Errorf("%w: %s is not the opened repository", ErrUnresolvable, repoURL)
	}
	return nil
}

// List reads src's skills and plugins at the commit its ref points at now. A
// failed read is the repository with its error. refresh reads a truncated
// listing again when it is older than minRefresh.
func (a *Access) List(ctx context.Context, src Source, refresh bool) Repository {
	now := time.Now()
	failed := func(err error) Repository {
		return Repository{RepoURL: a.repo.url(), Ref: src.Ref, Path: src.Path, ReadOnly: src.ReadOnly, Private: true, Skills: []Skill{}, Plugins: []Plugin{}, Error: err.Error(), FetchedAt: &now}
	}
	if err := a.holds(src.URL); err != nil {
		return failed(err)
	}
	ref := src.Ref
	if ref == "" {
		ref = a.meta.DefaultBranch
	}
	commit, err := a.GitHead(ctx, src.URL, ref)
	if err != nil {
		return failed(err)
	}
	key := contentKey(a.repo, commit, src.Path)
	// A listing that lost files to the user's own failed reads (their rate
	// limit, a grant that ended meanwhile) is theirs alone.
	own := "user " + a.user + " " + key
	e, ok := a.d.opened.Get(key)
	if !ok {
		e, ok = a.d.opened.Get(own)
	}
	if ok && e.repo.Truncated {
		ok = now.Before(e.expires) && (!refresh || now.Sub(*e.repo.FetchedAt) < minRefresh)
	}
	if !ok {
		// A user's own calls share a read, and it outlives a caller that
		// gives up: the next call finds the listing.
		v, err, _ := a.d.reads.Do("opened "+key+" "+a.user, func() (any, error) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readTimeout)
			defer cancel()
			repo, lossy, err := a.d.readAt(ctx, a.forge, a.repo, src.Path, commit)
			if err != nil {
				return openedEntry{}, err
			}
			read := time.Now()
			repo.Private, repo.FetchedAt = true, &read
			e := openedEntry{repo: repo, expires: read.Add(a.d.cfg.CacheTTL)}
			if lossy {
				a.d.opened.Add(own, e)
			} else {
				a.d.opened.Add(key, e)
			}
			return e, nil
		})
		if err != nil {
			return failed(contentError(a.repo, commit, err))
		}
		e = v.(openedEntry)
	}
	repo := e.repo
	repo.Ref, repo.ReadOnly = ref, src.ReadOnly
	return repo
}

// GitHead is Resolver.GitHead as the user.
func (a *Access) GitHead(ctx context.Context, repoURL, ref string) (string, error) {
	if err := a.holds(repoURL); err != nil {
		return "", err
	}
	return gitHead(ctx, a.forge, a.repo, repoURL, ref, &a.meta)
}

// ClaudeFormatPlugin is Resolver.ClaudeFormatPlugin as the user.
func (a *Access) ClaudeFormatPlugin(ctx context.Context, repoURL, commit, path string) (bool, error) {
	if err := a.holds(repoURL); err != nil {
		return false, err
	}
	return claudeFormatPlugin(ctx, a.forge, a.repo, repoURL, commit, path)
}

// PathExists is Resolver.PathExists as the user.
func (a *Access) PathExists(ctx context.Context, repoURL, commit, path string) (bool, error) {
	if err := a.holds(repoURL); err != nil {
		return false, err
	}
	return pathExists(ctx, a.forge, a.repo, repoURL, commit, path)
}

// CommitExists is Resolver.CommitExists as the user.
func (a *Access) CommitExists(ctx context.Context, repoURL, commit string) error {
	if err := a.holds(repoURL); err != nil {
		return err
	}
	return commitExists(ctx, a.forge, a.repo, repoURL, commit)
}

// Skill is Discoverer.Skill as the user.
func (a *Access) Skill(ctx context.Context, repoURL, commit, dir string) (*SkillContent, error) {
	e, err := a.skillAt(ctx, repoURL, commit, dir)
	return e.answer(err)
}

// SkillFile is Discoverer.SkillFile as the user.
func (a *Access) SkillFile(ctx context.Context, repoURL, commit, dir, file string) (*FileContent, error) {
	e, err := a.skillAt(ctx, repoURL, commit, dir)
	if err != nil {
		return nil, err
	}
	return a.d.readFile(ctx, a.forge, a.repo, e, commit, dir, file)
}

// skillAt caches a skill it read, never a miss: what one user's read did not
// find says nothing to another.
func (a *Access) skillAt(ctx context.Context, repoURL, commit, dir string) (skillEntry, error) {
	if err := a.holds(repoURL); err != nil {
		return skillEntry{}, err
	}
	key := contentKey(a.repo, commit, dir)
	if e, ok := a.d.openedContents.Get(key); ok {
		return e, nil
	}
	e, err := a.d.readSkill(ctx, a.forge, a.repo, commit, dir)
	if err == nil {
		a.d.openedContents.Add(key, e)
	}
	return e, err
}
