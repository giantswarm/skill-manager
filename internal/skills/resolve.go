package skills

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/giantswarm/skill-manager/internal/lru"
	"github.com/giantswarm/skill-manager/internal/oci"
)

// CommitPattern is a full commit id (40 or 64 hex characters), the
// immutable git source the api.kagent.dev/v1alpha3 template requires.
var CommitPattern = regexp.MustCompile(`^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

// ErrUnresolvable marks a reference that could not be resolved to a pin; the
// message names the repository or image and the reason.
var ErrUnresolvable = errors.New("unresolvable skill reference")

// ErrNotFound marks an ErrUnresolvable whose repository, ref, path or image
// the source does not know; ErrUpstream one the source failed to answer.
var (
	ErrNotFound = errors.New("not found")
	ErrUpstream = errors.New("upstream failure")
	// ErrNotAllowed marks an ErrUnresolvable whose source skill-manager may
	// not ask (an OCI registry off the allowlist).
	ErrNotAllowed = errors.New("not allowed")
)

// Resolver pins skill references: a git branch or tag to its head commit, a
// repository to its default branch, an OCI tag to its digest. It is the
// composer's path to immutable sources and the migration's.
type Resolver struct {
	gh       *github
	hosts    hosts
	registry *oci.Registry

	access *lru.Cache[string, accessEntry]
	meta   *lru.Cache[string, metaEntry]
}

// resolverCacheMax bounds the per-user access answers and the repository
// metadata.
const resolverCacheMax = 4096

// metaTTL is how long a repository's metadata (default branch, visibility)
// is reused: within one resolve and the calls right after it.
const metaTTL = time.Minute

type metaEntry struct {
	meta  repoMeta
	until time.Time
}

// ErrNotReadable marks a private skill repository the user asking cannot
// read: no agent of theirs may reference it.
var ErrNotReadable = errors.New("skill repository not readable")

// NewResolver builds a resolver for the GitHub API at apiURL (tokens nil for
// anonymous) and the OCI registries registry allows; nil allows
// oci.DefaultHosts.
func NewResolver(apiURL string, tokens TokenSource, client *http.Client, registry *oci.Registry) *Resolver {
	if registry == nil {
		registry = oci.NewRegistry(nil, nil)
	}
	gh := newGitHub(apiURL, tokens, client)
	return &Resolver{gh: gh, hosts: newHosts(gh, nil), registry: registry,
		access: lru.New[string, accessEntry](resolverCacheMax), meta: lru.New[string, metaEntry](resolverCacheMax)}
}

// WithGitLab lets the resolver pin repositories of these GitLab instances too.
func (r *Resolver) WithGitLab(instances []*GitLab) *Resolver {
	r.hosts = newHosts(r.gh, instances)
	return r
}

// find is the repository repoURL names; ErrUnresolvable when it is on no
// configured host.
func (r *Resolver) find(repoURL string) (gitRepo, error) {
	repo, err := r.hosts.find(repoURL)
	if err != nil {
		return gitRepo{}, fmt.Errorf("%w: %v", ErrUnresolvable, err)
	}
	return repo, nil
}

// repository is the metadata of repo, reused for metaTTL.
func (r *Resolver) repository(ctx context.Context, repo gitRepo) (repoMeta, error) {
	key := repo.key()
	if e, ok := r.meta.Get(key); ok && time.Now().Before(e.until) {
		return e.meta, nil
	}
	m, err := repo.host.shared.repository(ctx, repo.owner, repo.name)
	if err != nil {
		return repoMeta{}, err
	}
	r.meta.Add(key, metaEntry{meta: m, until: time.Now().Add(metaTTL)})
	return m, nil
}

// accessTTL is how long a user's answer for a repository is reused.
const accessTTL = 5 * time.Minute

type accessEntry struct {
	err   error
	until time.Time
}

// RequireReadable refuses a private repoURL: a public repository is
// readable by everyone, and a private one only through RequireReadableAs,
// with the user's own token.
func (r *Resolver) RequireReadable(ctx context.Context, repoURL string) error {
	repo, err := r.find(repoURL)
	if err != nil {
		return err
	}
	key := repo.key()
	e, ok := r.access.Get(key)
	if ok && time.Now().Before(e.until) {
		if e.err != nil {
			return refusal(repo, repoURL)
		}
		return nil
	}
	err = r.readable(ctx, repoURL, repo)
	if err != nil && !errors.Is(err, ErrNotReadable) {
		return err // a failed lookup is not cached
	}
	r.access.Add(key, accessEntry{err: err, until: time.Now().Add(accessTTL)})
	return err
}

func (r *Resolver) readable(ctx context.Context, repoURL string, repo gitRepo) error {
	meta, err := r.repository(ctx, repo)
	if err != nil {
		return unresolvable(ctx, repo.host.shared, repoURL, "the visibility", err)
	}
	if meta.Private {
		return refusal(repo, repoURL)
	}
	return nil
}

// refusal is RequireReadable's answer for a repository the public cannot
// read. It is worded for the call it answers: a cached refusal in the spelling
// of whoever asked first would tell that someone knows the repository.
func refusal(repo gitRepo, repoURL string) error {
	if repo.host.gitlab != nil {
		return notReadable(repo)
	}
	return fmt.Errorf("%w: %s is private: skill-manager checks it with your GitHub grant (github.tokenExchange)", ErrNotReadable, repoURL)
}

// notReadable is the one answer for a GitLab project the public cannot read
// and for one that does not exist.
func notReadable(r gitRepo) error {
	return fmt.Errorf("%w: %s does not exist or is not public", ErrNotReadable, r.url())
}

// ErrUserAccessTokenRefused marks a user's access token its host does not
// accept (401): their grant is gone or expired.
var ErrUserAccessTokenRefused = errors.New("the Git host refused the user access token")

// RequireReadableAs refuses repoURL unless GitHub lets the holder of
// userAccessToken, the user's access token of skill-manager's GitHub App, read it.
// Visibility is the configured token's view, shared by every user; a
// public repository is readable by everyone and never sends userAccessToken. A
// private one is readable when GET /repos/{owner}/{repo} as the user
// answers 200; 404 and 403 are not readable. A refusal is reused for
// accessTTL per token; access is asked each call, so a revoked grant or lost
// access shows on the next call. On a GitLab host the token is asked for the
// repository's own content, and a refusal is not cached.
func (r *Resolver) RequireReadableAs(ctx context.Context, repoURL, userAccessToken string) error {
	repo, err := r.find(repoURL)
	if err != nil {
		return err
	}
	meta, err := r.repository(ctx, repo)
	if err != nil {
		return unresolvable(ctx, repo.host.shared, repoURL, "the visibility", err)
	}
	if !meta.Private {
		return nil
	}
	if repo.readAsUser(meta) {
		_, _, err := repo.host.gitlab.open(ctx, repo, userAccessToken)
		return err
	}
	if userAccessToken == "" {
		return fmt.Errorf("%w: you cannot read %s: it is private and skill-manager has no GitHub grant of yours", ErrNotReadable, repoURL)
	}
	sum := sha256.Sum256([]byte(userAccessToken))
	key := "token:" + hex.EncodeToString(sum[:]) + " " + repo.key()
	if e, ok := r.access.Get(key); ok && time.Now().Before(e.until) {
		return e.err
	}
	err = r.gh.readableBy(ctx, repo.owner, repo.name, userAccessToken)
	var api *apiError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &api) && api.status == http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", ErrUserAccessTokenRefused, repoURL)
	case errors.As(err, &api) && !api.rateLimited && (api.status == http.StatusNotFound || api.status == http.StatusForbidden):
		err = fmt.Errorf("%w: %s is private and your GitHub account cannot read it; ask its owners for read access", ErrNotReadable, repoURL)
	default:
		return fmt.Errorf("%w: %w: your access to %s could not be read: %v", ErrUnresolvable, ErrUpstream, repoURL, err)
	}
	r.access.Add(key, accessEntry{err: err, until: time.Now().Add(accessTTL)})
	return err
}

// GitHead resolves ref (a branch, tag or commit; empty for the default
// branch) of repoURL to the commit it points at. A commit id is checked to
// exist. A repository that cannot be read — private without a token, or
// missing — is ErrUnresolvable naming it.
func (r *Resolver) GitHead(ctx context.Context, repoURL, ref string) (string, error) {
	repo, err := r.find(repoURL)
	if err != nil {
		return "", err
	}
	var meta *repoMeta
	if ref == "" {
		m, err := r.repository(ctx, repo)
		if err != nil {
			return "", unresolvable(ctx, repo.host.shared, repoURL, "its default branch", err)
		}
		meta = &m
	}
	return gitHead(ctx, repo.host.shared, repo, repoURL, ref, meta)
}

func gitHead(ctx context.Context, f forge, repo gitRepo, repoURL, ref string, meta *repoMeta) (string, error) {
	if ref == "" {
		ref = meta.DefaultBranch
	}
	sha, err := resolve(ctx, f, repo, ref, meta)
	if err != nil {
		return "", unresolvable(ctx, f, repoURL, "ref "+ref, err)
	}
	return sha, nil
}

// ClaudeFormatPlugin reports whether the plugin at path of repoURL at commit
// is Claude-format: a .claude-plugin/plugin.json manifest and no root
// plugin.json, the rule kagent's plugin materializer applies. A plugin with
// neither manifest is not Claude-format.
func (r *Resolver) ClaudeFormatPlugin(ctx context.Context, repoURL, commit, path string) (bool, error) {
	repo, err := r.find(repoURL)
	if err != nil {
		return false, err
	}
	return claudeFormatPlugin(ctx, repo.host.shared, repo, repoURL, commit, path)
}

func claudeFormatPlugin(ctx context.Context, f forge, repo gitRepo, repoURL, commit, path string) (bool, error) {
	for _, manifest := range []string{agentPluginsManifest, claudeManifest} {
		_, err := f.raw(ctx, repo.owner, repo.name, joinPluginPath(path, manifest), commit)
		switch {
		case err == nil:
			return manifest == claudeManifest, nil
		case answered(err, http.StatusNotFound):
			continue
		default:
			return false, unresolvable(ctx, f, repoURL, "the plugin manifest at "+commit, err)
		}
	}
	return false, nil
}

// PathExists reports whether repoURL has a file or a directory at path at
// commit, without transferring it; "" is the repository root, which always
// exists.
func (r *Resolver) PathExists(ctx context.Context, repoURL, commit, path string) (bool, error) {
	repo, err := r.find(repoURL)
	if err != nil {
		return false, err
	}
	return pathExists(ctx, repo.host.shared, repo, repoURL, commit, path)
}

func pathExists(ctx context.Context, f forge, repo gitRepo, repoURL, commit, path string) (bool, error) {
	path = strings.Trim(path, "/")
	if path == "" {
		return true, nil
	}
	ok, err := f.exists(ctx, repo.owner, repo.name, path, commit)
	if err != nil {
		return false, unresolvable(ctx, f, repoURL, "path "+path+" at "+commit, err)
	}
	return ok, nil
}

// CommitExists refuses a commit repoURL does not have (ErrNotFound).
func (r *Resolver) CommitExists(ctx context.Context, repoURL, commit string) error {
	repo, err := r.find(repoURL)
	if err != nil {
		return err
	}
	return commitExists(ctx, repo.host.shared, repo, repoURL, commit)
}

func commitExists(ctx context.Context, f forge, repo gitRepo, repoURL, commit string) error {
	if _, err := f.headCommit(ctx, repo.owner, repo.name, commit); err != nil {
		return unresolvable(ctx, f, repoURL, "commit "+commit, err)
	}
	return nil
}

func joinPluginPath(dir, file string) string {
	dir = strings.Trim(dir, "/")
	if dir == "" {
		return file
	}
	return dir + "/" + file
}

// unresolvable explains a failed lookup: a 404 is a private or missing
// repository, which without a token cannot be told apart, and a 422 a ref
// GitHub does not know; both are ErrNotFound, every other failure
// ErrUpstream.
func unresolvable(ctx context.Context, f forge, repoURL, what string, err error) error {
	switch {
	case answered(err, http.StatusNotFound):
		return fmt.Errorf("%w: %w: %s of %s could not be resolved: %s", ErrUnresolvable, ErrNotFound, what, repoURL, f.missing(ctx))
	case answered(err, http.StatusUnprocessableEntity):
		return fmt.Errorf("%w: %w: %s of %s could not be resolved: %v", ErrUnresolvable, ErrNotFound, what, repoURL, err)
	}
	return fmt.Errorf("%w: %w: %s of %s could not be resolved: %v", ErrUnresolvable, ErrUpstream, what, repoURL, err)
}

// OCIDigest pins an OCI reference: one already carrying a digest is returned
// in its pinned form; a tagged one (no tag: latest) is resolved against the
// registry.
func (r *Resolver) OCIDigest(ctx context.Context, ref string) (string, error) {
	img, err := oci.ParseImageReference(ref)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnresolvable, err)
	}
	if img.Digest != "" {
		// Already pinned: nothing to ask, but only an allowed registry's.
		if err := r.registry.Allowed(img.Host); err != nil {
			return "", fmt.Errorf("%w: %w: OCI skill %s: %v", ErrUnresolvable, ErrNotAllowed, ref, err)
		}
		return img.Pinned(), nil
	}
	tag := img.Tag
	if tag == "" {
		tag = "latest"
	}
	digest, err := r.registry.ManifestDigest(ctx, img.Reference, tag)
	if err != nil {
		cause := ErrUpstream
		switch {
		case errors.Is(err, oci.ErrNotFound):
			cause = ErrNotFound
		case errors.Is(err, oci.ErrHostNotAllowed):
			cause = ErrNotAllowed
		}
		return "", fmt.Errorf("%w: %w: OCI skill %s could not be resolved to a digest: %v", ErrUnresolvable, cause, ref, err)
	}
	img.Digest = digest
	return img.Pinned(), nil
}
