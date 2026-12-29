package skills

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	gitforge "github.com/giantswarm/gitops-commit/forge"
	gitlabapi "github.com/giantswarm/gitops-commit/forge/gitlab"
)

// GitLabConfig is a GitLab instance skill sources may live on.
type GitLabConfig struct {
	// Name names the instance in its connect URL, in answers and in logs: a
	// DNS label, and not GitHub's.
	Name string
	// URL is the instance's web URL, https, with its port and base path if it
	// has them.
	URL string
	// HTTPClient reaches the instance; nil trusts the system's certificate
	// authorities.
	HTTPClient *http.Client
}

// GitLab is a configured GitLab instance. Projects everyone can read are read
// without a credential; every other one is read with each user's own token
// (Discoverer.Open, access.go).
type GitLab struct {
	host      Host
	web       string
	base      *url.URL
	client    *http.Client
	anonymous forge
}

var hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// projectSegment is one segment of a GitLab project path. None starts with a
// dash, so no route below a project (/-/tree/main) reads as one.
var projectSegment = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*$`)

// NewGitLab checks cfg. It sends no request.
func NewGitLab(cfg GitLabConfig) (*GitLab, error) {
	if !hostName.MatchString(cfg.Name) || cfg.Name == GitHub.Name {
		return nil, fmt.Errorf("git host name %q must be a DNS label other than %q", cfg.Name, GitHub.Name)
	}
	base, ok := parseWebURL(cfg.URL)
	if !ok || (base.Path != "" && path.Clean(base.Path) != base.Path) {
		return nil, fmt.Errorf("git host %s: url must be an https URL without user information, query or fragment", cfg.Name)
	}
	if base.Host == "github.com" {
		return nil, fmt.Errorf("git host %s: github.com is no GitLab instance", cfg.Name)
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	bounded := *client
	bounded.Transport = boundedTransport{next: transportOf(client)}
	web := base.String()
	host := Host{Name: cfg.Name, DisplayName: "GitLab (" + strings.TrimPrefix(web, "https://") + ")"}
	g := &GitLab{host: host, web: web, base: base, client: &bounded}
	anonymous, err := g.as("")
	if err != nil {
		return nil, fmt.Errorf("git host %s: %w", cfg.Name, err)
	}
	g.anonymous = anonymous
	return g, nil
}

// Host names the instance.
func (g *GitLab) Host() Host { return g.host }

// URL is the instance's web URL without a trailing slash.
func (g *GitLab) URL() string { return g.web }

// Overlaps reports whether a repository URL could belong to both instances.
func (g *GitLab) Overlaps(other *GitLab) bool {
	a, b := g.web+"/", other.web+"/"
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// parseWebURL is raw as a base URL in one form: a lower-case host, no default
// port, no trailing slash. It takes no escapes, so what is compared is what is
// requested.
func parseWebURL(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, `?#%\`) {
		return nil, false
	}
	return &url.URL{Scheme: "https", Host: strings.TrimSuffix(strings.ToLower(u.Host), ":443"), Path: strings.TrimRight(u.Path, "/")}, true
}

// parse splits <url>/<group>[/<subgroup>...]/<project>, with .git or a
// trailing slash or without.
func (g *GitLab) parse(repoURL string) (owner, name string, ok bool) {
	u, ok := parseWebURL(repoURL)
	if !ok || u.Host != g.base.Host {
		return "", "", false
	}
	project, ok := strings.CutPrefix(u.Path, g.base.Path+"/")
	if !ok {
		return "", "", false
	}
	project = strings.TrimSuffix(project, ".git")
	for segment := range strings.SplitSeq(project, "/") {
		if !projectSegment.MatchString(segment) || segment == "." || segment == ".." {
			return "", "", false
		}
	}
	slash := strings.LastIndexByte(project, '/')
	if slash < 0 {
		return "", "", false
	}
	return project[:slash], project[slash+1:], true
}

// as reads the instance with token, a user's access token ("" for none). The
// reader refuses redirects, so the token reaches this instance only.
func (g *GitLab) as(token string) (forge, error) {
	client := *g.client
	if token != "" {
		client.Transport = bearerTransport{token: token, next: client.Transport}
	}
	reader, err := gitlabapi.New(g.web, &client)
	if err != nil {
		return nil, err
	}
	return &gitlabForge{host: g.host.DisplayName, anonymous: token == "", reader: reader}, nil
}

// open proves that the holder of token, a user's access token, can read r's
// repository, and returns the forge that reads it as them. A project that does
// not exist and one they cannot read are the same ErrNotFound; a token GitLab
// does not accept is ErrUserAccessTokenRefused.
func (g *GitLab) open(ctx context.Context, r gitRepo, token string) (forge, repoMeta, error) {
	if token == "" {
		return nil, repoMeta{}, notReadable(r)
	}
	f, err := g.as(token)
	if err != nil {
		return nil, repoMeta{}, err
	}
	meta, err := f.repository(ctx, r.owner, r.name)
	switch {
	case err == nil:
		return f, meta, nil
	case answered(err, http.StatusUnauthorized):
		return nil, repoMeta{}, fmt.Errorf("%w: %s", ErrUserAccessTokenRefused, r.url())
	case answered(err, http.StatusForbidden, http.StatusNotFound):
		return nil, repoMeta{}, fmt.Errorf("%w: %w: %s does not exist or you cannot read it", ErrUnresolvable, ErrNotFound, r.url())
	}
	return nil, repoMeta{}, fmt.Errorf("%w: %w: your access to %s could not be read: %v", ErrUnresolvable, ErrUpstream, r.url(), err)
}

// maxTreeEntries bounds the tree entries one listing reads: GitLab serves 100
// a request, and a user may name any project. A variable for the tests.
var maxTreeEntries = 10_000

// gitlabForge reads one GitLab instance with one credential.
type gitlabForge struct {
	host      string
	anonymous bool
	reader    *gitlabapi.Reader
}

// repository reads the default branch of a project whose repository the
// credential can read: the commit is asked for too, since GitLab shows a
// project to people who may not read its code. Without a credential, a project
// GitLab does not serve is Private, whether it is private, internal or missing.
func (g *gitlabForge) repository(ctx context.Context, owner, repo string) (repoMeta, error) {
	meta, err := g.readRepository(ctx, owner, repo)
	if g.anonymous && answered(err, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound) {
		return repoMeta{Private: true}, nil
	}
	return meta, err
}

func (g *gitlabForge) readRepository(ctx context.Context, owner, repo string) (repoMeta, error) {
	project := owner + "/" + repo
	found, exists, err := g.reader.ReadProject(ctx, project, false)
	if err != nil {
		return repoMeta{}, g.answer(project, err)
	}
	if !exists || found.DefaultBranch == "" {
		return repoMeta{}, g.notFound(project)
	}
	if _, err := g.headCommit(ctx, owner, repo, found.DefaultBranch); err != nil {
		return repoMeta{}, err
	}
	return repoMeta{DefaultBranch: found.DefaultBranch}, nil
}

func (g *gitlabForge) headCommit(ctx context.Context, owner, repo, ref string) (string, error) {
	if err := CheckRef(ref); err != nil {
		return "", err
	}
	target := owner + "/" + repo + "@" + ref
	if ref == "" {
		// The default branch of a project this credential cannot read.
		return "", g.notFound(target)
	}
	commit, err := g.reader.ReadCommit(ctx, owner+"/"+repo, ref)
	if err != nil {
		return "", g.answer(target, err)
	}
	if CommitPattern.MatchString(ref) && !strings.EqualFold(commit.ID, ref) {
		// An annotated tag's own id, which GitLab follows to its commit.
		return "", g.notFound(target)
	}
	return commit.ID, nil
}

func (g *gitlabForge) tree(ctx context.Context, owner, repo, commit, dir string) (gitTree, error) {
	list, err := g.reader.ListBlobs(ctx, gitforge.Repository{Owner: owner, Name: repo}, commit, dir, maxTreeEntries)
	err = g.answer(owner+"/"+repo+"@"+commit, err)
	switch {
	case dir != "" && (answered(err, http.StatusNotFound) || (err == nil && len(list.Blobs) == 0 && !list.Truncated)):
		return gitTree{}, missingDir(dir, commit)
	case err != nil:
		return gitTree{}, err
	}
	out := gitTree{Tree: make([]treeEntry, len(list.Blobs)), Truncated: list.Truncated, unsized: true}
	for i, blob := range list.Blobs {
		out.Tree[i] = treeEntry{Path: blob.Path, Type: "blob", SHA: blob.ID}
	}
	return out, nil
}

func (g *gitlabForge) raw(ctx context.Context, owner, repo, path, commit string) (string, error) {
	content, err := g.reader.ReadFile(ctx, gitforge.Repository{Owner: owner, Name: repo}, commit, path)
	return string(content), g.answer(owner+"/"+repo+"@"+commit+":"+path, err)
}

func (g *gitlabForge) size(ctx context.Context, owner, repo, path, commit string) (int64, error) {
	info, err := g.reader.StatFile(ctx, gitforge.Repository{Owner: owner, Name: repo}, commit, path)
	return info.Size, g.answer(owner+"/"+repo+"@"+commit+":"+path, err)
}

func (g *gitlabForge) exists(ctx context.Context, owner, repo, path, commit string) (bool, error) {
	// The tree and the files are served for an annotated tag's own id too,
	// which is no commit to pin.
	if _, err := g.headCommit(ctx, owner, repo, commit); err != nil {
		return false, err
	}
	project := gitforge.Repository{Owner: owner, Name: repo}
	// A skill or a plugin is a directory: ask for one first. GitLab before
	// 17.7 answers an empty list for a directory that does not exist.
	list, err := g.reader.ListBlobs(ctx, project, commit, path, 1)
	if errors.Is(err, gitforge.ErrFileNotFound) || (err == nil && len(list.Blobs) == 0 && !list.Truncated) {
		_, err = g.reader.StatFile(ctx, project, commit, path)
	}
	err = g.answer(owner+"/"+repo+"@"+commit+":"+path, err)
	if answered(err, http.StatusNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (g *gitlabForge) missing(context.Context) string {
	return g.host + " answered 404 — the project, the ref or the path does not exist, or you cannot read it"
}

func (g *gitlabForge) notFound(target string) error {
	return &apiError{host: g.host, status: http.StatusNotFound, target: target}
}

// answer is err as the host's answer, when it is one.
func (g *gitlabForge) answer(target string, err error) error {
	if err == nil {
		return nil
	}
	if auth, ok := errors.AsType[*gitforge.AuthError](err); ok {
		return &apiError{host: g.host, status: auth.Status, target: target}
	}
	if status, ok := errors.AsType[*gitlabapi.StatusError](err); ok {
		if status.Status/100 == 3 {
			return &apiError{host: g.host, status: status.Status, target: target, body: "a redirect, which is not followed: the project may have moved, or a proxy asks for a sign-in"}
		}
		return &apiError{host: g.host, status: status.Status, target: target, rateLimited: status.Status == http.StatusTooManyRequests}
	}
	if errors.Is(err, gitforge.ErrFileNotFound) || errors.Is(err, gitforge.ErrInvalidRequest) {
		// An invalid request names a commit or path GitLab cannot have.
		return g.notFound(target)
	}
	return fmt.Errorf("%s: %w", g.host, err)
}

func transportOf(client *http.Client) http.RoundTripper {
	if client.Transport != nil {
		return client.Transport
	}
	return http.DefaultTransport
}

// bearerTransport sends requests with a user's access token.
type bearerTransport struct {
	token string
	next  http.RoundTripper
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	return t.next.RoundTrip(req)
}

// maxAnswerBytes bounds one answer of a GitLab instance: a user may name a
// project whose SKILL.md is any size.
const maxAnswerBytes = 8 << 20

var errAnswerTooLarge = fmt.Errorf("the answer is larger than %d MiB", maxAnswerBytes>>20)

// boundedTransport fails the read of an answer past maxAnswerBytes.
type boundedTransport struct{ next http.RoundTripper }

func (t boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &boundedBody{ReadCloser: resp.Body, left: maxAnswerBytes}
	return resp, nil
}

type boundedBody struct {
	io.ReadCloser
	left int64
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, errAnswerTooLarge
	}
	// One byte past the bound tells an answer of exactly the bound from a
	// longer one.
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return n - 1, errAnswerTooLarge
	}
	return n, err
}
