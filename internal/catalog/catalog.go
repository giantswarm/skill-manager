// Package catalog is skill-manager's service: the configured skill sources,
// the skills they hold, and the pins agents mount them by. The MCP tools and
// the REST API are two views of it; both act for the user. A private
// repository's Git host decides whether it is theirs to read, as the user,
// with their own access token at that host (Grant).
package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/giantswarm/skill-manager/internal/oci"
	"github.com/giantswarm/skill-manager/internal/skills"
)

// What a failed call is: the REST API answers 400, 403, 404 and 502 for
// them, the MCP tools name them.
var (
	ErrInvalid   = errors.New("invalid")
	ErrForbidden = errors.New("forbidden")
	ErrNotFound  = skills.ErrNotFound
	ErrUpstream  = skills.ErrUpstream
)

// Lister is skill discovery (skills.Discoverer).
type Lister interface {
	// List discovers the skills of every configured source, or of
	// repository alone; refresh re-reads a listing older than 10 seconds.
	List(ctx context.Context, repository, ref string, refresh bool) (*skills.Result, error)
	// SourceRef is the ref of the configured source holding path of
	// repoURL; "" for none or the default branch.
	SourceRef(repoURL, path string) string
	// Sources are the configured sources.
	Sources() []skills.Source
	// Head is what a source's ref resolves to now, without its skills.
	Head(ctx context.Context, src skills.Source) (skills.Head, error)
	// Holds reports whether a configured source holds dir of repoURL.
	Holds(repoURL, dir string) bool
	// Host is the configured Git host repoURL is on.
	Host(repoURL string) skills.Host
	// CloneURL is the URL git clones repoURL at.
	CloneURL(repoURL string) string
	// Open is the user's own access to a GitLab project the public cannot
	// read; nil for a github.com repository.
	Open(ctx context.Context, repoURL, userAccessToken string) (*skills.Access, error)
	ContentReader
}

// ContentReader reads skills at a commit: with the credential every user
// shares (Lister), or as one user (skills.Access).
type ContentReader interface {
	// Skill reads a skill's SKILL.md and file list at a full commit.
	Skill(ctx context.Context, repoURL, commit, dir string) (*skills.SkillContent, error)
	// SkillFile reads one file of a skill at a full commit.
	SkillFile(ctx context.Context, repoURL, commit, dir, file string) (*skills.FileContent, error)
}

// Pinner resolves mutable references to pins (skills.Resolver).
type Pinner interface {
	OCIDigest(ctx context.Context, ref string) (string, error)
	RequireReadable(ctx context.Context, repoURL string) error
	RequireReadableAs(ctx context.Context, repoURL, userAccessToken string) error
	GitPinner
}

// GitPinner looks up what a git item is pinned by: with the credential every
// user shares (Pinner), or as one user (skills.Access).
type GitPinner interface {
	GitHead(ctx context.Context, repoURL, ref string) (string, error)
	ClaudeFormatPlugin(ctx context.Context, repoURL, commit, path string) (bool, error)
	PathExists(ctx context.Context, repoURL, commit, path string) (bool, error)
	CommitExists(ctx context.Context, repoURL, commit string) error
}

// Service is the catalog.
type Service struct {
	skills Lister
	pinner Pinner
	// grants fetch the user's grant for a private repository, one per Git
	// host; a host without one refuses its private repositories.
	grants []hostGrant
}

// New builds the service.
func New(l Lister, p Pinner) *Service { return &Service{skills: l, pinner: p} }

// Source is a configured skill source and the commit its ref resolves to
// now.
type Source struct {
	URL      string `json:"url"`
	Ref      string `json:"ref,omitempty"`
	Path     string `json:"path,omitempty"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Commit   string `json:"commit,omitempty"`
	// Error says why the source could not be read, or why the user may
	// not see its commit.
	Error string `json:"error,omitempty"`
}

// Sources lists the configured sources, each with the commit its ref
// resolves to now (cached for the cache TTL), without reading their skills.
// A private source is listed only to a user who can read it; the others
// are counted in Withheld, without their URLs. A source whose head cannot be
// read is listed with its error. Listing never asks for a grant: without
// one, Withheld names the App that would show them.
func (s *Service) Sources(ctx context.Context) ([]Source, Withheld, error) {
	list := s.skills.Sources()
	out := make([]Source, len(list))
	hidden := make([]*withheldEntry, len(list))
	grants := s.callGrants()
	var wg sync.WaitGroup
	for i, src := range list {
		out[i] = Source{URL: src.URL, Ref: src.Ref, Path: src.Path, ReadOnly: src.ReadOnly}
		wg.Go(func() {
			head, err := s.skills.Head(ctx, src)
			var access *skills.Access
			if head.Private || (err != nil && s.hidesUnknown(src.URL)) {
				var refused error
				if access, refused = s.open(ctx, src.URL, grants); refused != nil {
					hidden[i] = s.withheldFor(src.URL, refused)
					return
				}
			}
			if err == nil && head.Commit == "" {
				head.Commit, err = s.gitPinner(access).GitHead(ctx, src.URL, src.Ref)
			}
			out[i].Commit = head.Commit
			if err != nil {
				out[i].Error = err.Error()
			}
		})
	}
	wg.Wait()
	shown := make([]Source, 0, len(out))
	for i, src := range out {
		if hidden[i] == nil {
			shown = append(shown, src)
		}
	}
	return shown, withheldOf(hidden), nil
}

// gitPinner is access, or the shared credential's pinner without one.
func (s *Service) gitPinner(access *skills.Access) GitPinner {
	if access != nil {
		return access
	}
	return s.pinner
}

// hidesUnknown reports whether a repository whose visibility could not be
// read is treated as private: on a GitLab host, which does not tell a private
// project from a missing one.
func (s *Service) hidesUnknown(repoURL string) bool {
	host := s.skills.Host(repoURL)
	return host != skills.GitHub && host != (skills.Host{})
}

// withheldEntry is a repository a listing leaves out; host names its Git host
// to people, and grant is set when a missing grant is why.
type withheldEntry struct {
	host  string
	grant *ErrGrantRequired
}

// withheldFor is a private repository a listing leaves out because err kept
// it from confirming the user may read it; a missing grant is named, any
// other cause (a refusal, an unavailable check) is not, so the listing never
// tells which private repositories exist.
func (s *Service) withheldFor(repoURL string, err error) *withheldEntry {
	entry := &withheldEntry{host: s.skills.Host(repoURL).DisplayName}
	if grant, ok := errors.AsType[*ErrGrantRequired](err); ok {
		entry.grant = grant
	}
	return entry
}

// Listing is List's answer: the repositories the user may see and what was
// withheld.
type Listing struct {
	skills.Result
	Withheld
}

// List discovers the skills of every configured source, or of source alone
// (any repository URL of a configured Git host; a configured one keeps its ref
// and path). A
// private repository is listed only to a user who can read it. A configured
// one the user cannot read is counted in Withheld, without its URL. For a
// source the user named, the result gives its URL and why its skills are
// withheld. Listing never asks for a grant.
func (s *Service) List(ctx context.Context, source string, refresh bool) (*Listing, error) {
	res, err := s.skills.List(ctx, source, "", refresh)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	shown := make([]skills.Repository, len(res.Repositories))
	hidden := make([]*withheldEntry, len(res.Repositories))
	grants := s.callGrants()
	named := source != "" && s.hidesUnknown(source)
	var wg sync.WaitGroup
	for i, repo := range res.Repositories {
		wg.Go(func() { shown[i], hidden[i] = s.visible(ctx, repo, named, refresh, grants) })
	}
	wg.Wait()
	out := &Listing{Result: skills.Result{Repositories: make([]skills.Repository, 0, len(shown))}, Withheld: withheldOf(hidden)}
	for i, repo := range shown {
		if hidden[i] == nil {
			out.Repositories = append(out.Repositories, repo)
		}
	}
	if named && len(out.Repositories) == 0 {
		return s.refusedSource(source, out.GrantRequired), nil
	}
	return out, nil
}

// refusedSource answers for a GitLab project the user named and cannot read.
// It is made of what they named alone: the number of configured sources, their
// refs, paths and spelling, or when they were read would tell that the project
// is configured, and so that it exists.
func (s *Service) refusedSource(source string, grant *GrantHint) *Listing {
	msg := source + " does not exist or you cannot read it"
	if grant != nil {
		msg = fmt.Sprintf("%s does not exist or is not public; connect %s to see it if you can read it", source, s.skills.Host(source).DisplayName)
	}
	return &Listing{Result: skills.Result{Repositories: []skills.Repository{{
		RepoURL: source, Private: true, Skills: []skills.Skill{}, Plugins: []skills.Plugin{}, Error: msg,
	}}}, Withheld: Withheld{GrantRequired: grant}}
}

// visible is repo as the user may see it. A private repository, and one
// whose read failed (its visibility may be unknown), is checked against the
// user; refused, only its URL and why are left. A GitLab project the public
// cannot read is listed here, with the user's own token. For a repository the
// user named, not a configured one, a missing and an unreadable repository
// get the same answer: the listing does not tell which private repositories
// exist. A GitLab project the user named is always withheld, for List to
// answer (refusedSource).
func (s *Service) visible(ctx context.Context, repo skills.Repository, named, refresh bool, grants callGrants) (skills.Repository, *withheldEntry) {
	if !repo.Private && repo.Error == "" {
		return repo, nil
	}
	// A stale listing was public when it was read.
	private := repo.Private || (repo.Commit == "" && s.hidesUnknown(repo.RepoURL))
	access, err := s.open(ctx, repo.RepoURL, grants)
	if access != nil {
		return access.List(ctx, skills.Source{URL: repo.RepoURL, Ref: repo.Ref, Path: repo.Path, ReadOnly: repo.ReadOnly}, refresh), nil
	}
	if err == nil || (!private && !errors.Is(err, skills.ErrNotReadable) && !errors.Is(err, ErrNotFound)) {
		// Readable, or public with its own error to show.
		if repo.Commit == "" && repo.Error == "" {
			repo.Error = "the repository became public after this listing was read: list it again with refresh"
		}
		return repo, nil
	}
	configured := s.configured(repo.RepoURL)
	if named || (configured && private) {
		return skills.Repository{}, s.withheldFor(repo.RepoURL, err)
	}
	msg := err.Error()
	if !configured {
		msg = repo.RepoURL + " does not exist or you cannot read it"
	}
	return skills.Repository{RepoURL: repo.RepoURL, Ref: repo.Ref, Path: repo.Path, ReadOnly: repo.ReadOnly, Private: repo.Private, Skills: []skills.Skill{}, Plugins: []skills.Plugin{}, Error: msg, FetchedAt: repo.FetchedAt}, nil
}

// configured reports whether repoURL is a configured source's repository.
func (s *Service) configured(repoURL string) bool {
	for _, src := range s.skills.Sources() {
		if skills.SameRepository(src.URL, repoURL) {
			return true
		}
	}
	return false
}

// Request is what Resolve pins: skills and plugins, each a git or an OCI
// item.
type Request struct {
	Skills  []Item `json:"skills"`
	Plugins []Item `json:"plugins"`
}

// Item is one skill or plugin: a git repository (a ref, or a commit, at a
// path) or an OCI image. Pinned, Git carries the commit and no ref, OCI the
// reference by digest.
type Item struct {
	Name string `json:"name,omitempty"`
	// Path is the directory in the repository; "" is its root.
	Path string `json:"path,omitempty"`
	Git  *Git   `json:"git,omitempty"`
	OCI  *OCI   `json:"oci,omitempty"`
	// Skills is a plugin's skill selection, passed through.
	Skills []string `json:"skills,omitempty"`
	// ClaudeFormat is set on a pinned git plugin: whether it is a Claude Code
	// plugin (a .claude-plugin/plugin.json and no root plugin.json). true on
	// a requested plugin requires it: a git plugin that is not one is
	// refused (ErrInvalid), an OCI plugin cannot be checked and is refused.
	ClaudeFormat *bool `json:"claudeFormat,omitempty"`
}

// Git is a git source.
type Git struct {
	URL    string `json:"url"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
}

// OCI is an OCI image source.
type OCI struct {
	Ref string `json:"ref"`
}

// ItemError is a refused item: its list ("skills" or "plugins"), its index
// there, and why.
type ItemError struct {
	List  string
	Index int
	Err   error
}

func (e *ItemError) Error() string { return fmt.Sprintf("%s[%d]: %v", e.List, e.Index, e.Err) }

// Unwrap exposes the kind (ErrInvalid, ErrForbidden, ErrNotFound,
// ErrUpstream).
func (e *ItemError) Unwrap() error { return e.Err }

// Resolve pins every item for the user: a git item to the commit of its
// ref (none given: the ref of the configured source holding its path, else
// the default branch; a commit given stays), an OCI item to its digest. The
// user must be able to read every git repository (open: its host decides
// about a private one), and every path must exist at its commit. A git item
// is answered with the URL git clones it at. The first refused item fails the
// whole request.
func (s *Service) Resolve(ctx context.Context, req Request) (*Request, error) {
	req.Skills = append([]Item(nil), req.Skills...)
	req.Plugins = append([]Item(nil), req.Plugins...)
	for _, l := range []struct {
		name  string
		items []Item
	}{{"skills", req.Skills}, {"plugins", req.Plugins}} {
		for i, it := range l.items {
			cleaned, err := validate(it, l.name == "skills")
			if err != nil {
				return nil, &ItemError{List: l.name, Index: i, Err: fmt.Errorf("%w: %v", ErrInvalid, err)}
			}
			l.items[i] = cleaned
		}
	}
	r := &resolution{svc: s, grants: s.callGrants(), heads: map[string]string{}, opened: map[string]openedRepo{}, paths: map[string]bool{}}
	out := &Request{}
	var err error
	if out.Skills, err = r.pin(ctx, "skills", req.Skills); err != nil {
		return nil, err
	}
	if out.Plugins, err = r.pin(ctx, "plugins", req.Plugins); err != nil {
		return nil, err
	}
	return out, nil
}

// validate checks what needs no lookup and returns the item with its path
// cleaned as a source's is: relative, "." the root, never climbing out.
func validate(it Item, skill bool) (Item, error) {
	switch {
	case it.Git != nil && it.OCI != nil:
		return it, errors.New("has both git and oci; give exactly one source")
	case it.Git == nil && it.OCI == nil:
		return it, errors.New("has no source: give git: {url, ref | commit} or oci: {ref}")
	case it.Git != nil:
		g := it.Git
		switch {
		case strings.TrimSpace(g.URL) == "":
			return it, errors.New("git.url is required")
		case g.Ref != "" && g.Commit != "":
			return it, fmt.Errorf("gives both ref %q and commit %q; give the commit to keep, or the ref to have it resolved", g.Ref, g.Commit)
		case g.Commit != "" && !skills.CommitPattern.MatchString(g.Commit):
			return it, fmt.Errorf("git.commit %q is not a full commit id (40 or 64 hex characters)", g.Commit)
		}
		if err := skills.CheckRef(g.Ref); err != nil {
			return it, fmt.Errorf("git.%w", err)
		}
	default:
		if _, err := oci.ParseImageReference(it.OCI.Ref); err != nil {
			return it, fmt.Errorf("oci.ref: %v", err)
		}
		if skill && it.Path != "" {
			return it, errors.New("path is for git skills; an OCI skill is the whole image")
		}
		if it.ClaudeFormat != nil && *it.ClaudeFormat {
			return it, errors.New("claudeFormat is checked for git plugins only")
		}
	}
	if skill && it.ClaudeFormat != nil {
		return it, errors.New("claudeFormat is for plugins")
	}
	cleaned, err := skills.CleanPath(it.Path)
	if err != nil {
		return it, err
	}
	it.Path = cleaned
	return it, nil
}

// resolution is one Resolve: each repository ref, readability and path is
// looked up once, however many items share it. Its items are pinned one
// after another.
type resolution struct {
	svc    *Service
	grants callGrants

	heads  map[string]string
	opened map[string]openedRepo
	paths  map[string]bool
}

// openedRepo is what pins one repository's items for the user, or why they
// may not read it.
type openedRepo struct {
	pinner GitPinner
	err    error
}

func (r *resolution) pin(ctx context.Context, list string, items []Item) ([]Item, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]Item, 0, len(items))
	for i, it := range items {
		pinned, err := r.item(ctx, it, list == "plugins")
		if err != nil {
			return nil, &ItemError{List: list, Index: i, Err: err}
		}
		out = append(out, pinned)
	}
	return out, nil
}

func (r *resolution) item(ctx context.Context, it Item, plugin bool) (Item, error) {
	out := Item{Name: it.Name, Path: it.Path, Skills: it.Skills}
	if it.OCI != nil {
		// A digest is kept, but only an allowed registry's, and in the
		// pinned form a tag is.
		ref, err := r.svc.pinner.OCIDigest(ctx, it.OCI.Ref)
		if err != nil {
			return Item{}, classify(err)
		}
		out.OCI = &OCI{Ref: ref}
		return out, nil
	}
	url := strings.TrimSpace(it.Git.URL)
	pinner, err := r.open(ctx, url)
	if err != nil {
		return Item{}, err
	}
	commit := it.Git.Commit
	if commit != "" && strings.Trim(it.Path, "/") == "" {
		// No path check touches a given commit: ask for it.
		if err := pinner.CommitExists(ctx, url, commit); err != nil {
			return Item{}, classify(err)
		}
	}
	if commit == "" {
		ref := it.Git.Ref
		if ref == "" {
			ref = r.svc.skills.SourceRef(url, it.Path)
		}
		if commit, err = r.head(ctx, pinner, url, ref); err != nil {
			return Item{}, err
		}
	}
	if err := r.requirePath(ctx, pinner, url, commit, it.Path); err != nil {
		return Item{}, err
	}
	out.Git = &Git{URL: r.svc.skills.CloneURL(url), Commit: commit}
	if plugin {
		claude, err := pinner.ClaudeFormatPlugin(ctx, url, commit, it.Path)
		if err != nil {
			return Item{}, classify(err)
		}
		if !claude && it.ClaudeFormat != nil && *it.ClaudeFormat {
			return Item{}, fmt.Errorf("%w: %s at %s path %q is not a Claude Code plugin (a .claude-plugin/plugin.json and no root plugin.json)", ErrInvalid, url, commit, it.Path)
		}
		out.ClaudeFormat = &claude
	}
	return out, nil
}

func (r *resolution) open(ctx context.Context, url string) (GitPinner, error) {
	o, seen := r.opened[url]
	if !seen {
		access, err := r.svc.open(ctx, url, r.grants)
		if err != nil {
			o.err = classify(err)
		} else {
			o.pinner = r.svc.gitPinner(access)
		}
		r.opened[url] = o
	}
	return o.pinner, o.err
}

func (r *resolution) head(ctx context.Context, pinner GitPinner, url, ref string) (string, error) {
	key := url + "@" + ref
	head, ok := r.heads[key]
	if ok {
		return head, nil
	}
	head, err := pinner.GitHead(ctx, url, ref)
	if err != nil {
		return "", classify(err)
	}
	r.heads[key] = head
	return head, nil
}

func (r *resolution) requirePath(ctx context.Context, pinner GitPinner, url, commit, path string) error {
	path = strings.Trim(path, "/")
	if path == "" {
		return nil
	}
	key := url + "@" + commit + ":" + path
	exists, ok := r.paths[key]
	if !ok {
		var err error
		if exists, err = pinner.PathExists(ctx, url, commit, path); err != nil {
			return classify(err)
		}
		r.paths[key] = exists
	}
	if !exists {
		return fmt.Errorf("%w: path %q does not exist in %s at %s", ErrNotFound, path, url, commit)
	}
	return nil
}

// classify keeps a resolver error's kind and makes every other failure of a
// reference invalid: one the resolver could not even look up.
func classify(err error) error {
	if _, ok := errors.AsType[*ErrGrantRequired](err); ok {
		return err
	}
	switch {
	case errors.Is(err, skills.ErrNotReadable):
		return fmt.Errorf("%w: %w", ErrForbidden, err)
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrUpstream):
		return err
	}
	return fmt.Errorf("%w: %w", ErrInvalid, err)
}
