package skills

import (
	"context"
	"fmt"
	"strings"
)

// Host is a configured Git host.
type Host struct {
	// Name is its configured name.
	Name string
	// DisplayName names it to people.
	DisplayName string
}

// GitHub is github.com, always configured.
var GitHub = Host{Name: "github", DisplayName: "GitHub"}

// forge reads the repositories of one Git host with one credential. owner is
// everything before a repository's name: a GitHub owner, or a GitLab project's
// whole namespace.
type forge interface {
	// repository reads the default branch and the visibility.
	repository(ctx context.Context, owner, repo string) (repoMeta, error)
	// headCommit resolves a branch, tag or commit to the commit it points at.
	headCommit(ctx context.Context, owner, repo, ref string) (string, error)
	// tree lists the files below dir at commit, with repository-relative
	// paths; a dir that does not exist is ErrNotFound.
	tree(ctx context.Context, owner, repo, commit, dir string) (gitTree, error)
	raw(ctx context.Context, owner, repo, path, commit string) (string, error)
	// size is the size of a file of a tree that is unsized.
	size(ctx context.Context, owner, repo, path, commit string) (int64, error)
	// exists reports whether path is a file or a directory at commit.
	exists(ctx context.Context, owner, repo, path, commit string) (bool, error)
	// missing says why the host answered that it does not have what was asked.
	missing(ctx context.Context) string
}

// repoMeta is what a host says about a repository.
type repoMeta struct {
	DefaultBranch string `json:"default_branch"`
	// Private is true for a repository only its collaborators can read. On a
	// GitLab host it is one the public cannot read, which may not exist:
	// GitLab does not tell the two apart, and nor does skill-manager.
	Private bool `json:"private"`
}

// gitTree lists a repository's files at a commit.
type gitTree struct {
	Tree      []treeEntry `json:"tree"`
	Truncated bool        `json:"truncated"`
	// unsized is set when the host lists files without their sizes.
	unsized bool
}

type treeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Size int64  `json:"size"`
}

// host is one Git host skill sources may live on.
type host struct {
	Host
	// web is the canonical base of its repository URLs, without a slash.
	web string
	// expects is the form of its repository URLs, for messages.
	expects string
	// parse splits a repository URL of this host; false for any other URL.
	parse func(repoURL string) (owner, name string, ok bool)
	// shared reads with the credential every caller shares: the GitHub App's,
	// or none on a GitLab host.
	shared forge
	// gitlab is set for a GitLab host, whose private projects are read with
	// each user's own token.
	gitlab *GitLab
}

// gitRepo is a repository on a configured host.
type gitRepo struct {
	host  *host
	owner string
	name  string
}

// url is the canonical repository URL: without .git or a trailing slash.
func (r gitRepo) url() string { return r.host.web + "/" + r.owner + "/" + r.name }

// key identifies the repository in caches and comparisons.
func (r gitRepo) key() string { return strings.ToLower(r.url()) }

// readAsUser reports whether the repository is read with each user's own token
// alone: a GitLab project the public cannot read.
func (r gitRepo) readAsUser(meta repoMeta) bool { return r.host.gitlab != nil && meta.Private }

// hosts are the configured Git hosts. A URL of no configured host is refused
// before any request is made.
type hosts []*host

func newHosts(gh *github, gitlabs []*GitLab) hosts {
	out := hosts{{
		Host: GitHub, web: "https://github.com", expects: "https://github.com/<owner>/<repo>", shared: gh,
		parse: func(repoURL string) (string, string, bool) {
			owner, name, err := parseRepoURL(repoURL)
			return owner, name, err == nil
		},
	}}
	for _, g := range gitlabs {
		out = append(out, &host{Host: g.host, web: g.web, expects: g.web + "/<group>/<project>", parse: g.parse, shared: g.anonymous, gitlab: g})
	}
	return out
}

// find is the repository repoURL names on a configured host.
func (h hosts) find(repoURL string) (gitRepo, error) {
	for _, host := range h {
		if owner, name, ok := host.parse(repoURL); ok {
			return gitRepo{host: host, owner: owner, name: name}, nil
		}
	}
	if len(h) == 1 {
		_, _, err := parseRepoURL(repoURL)
		return gitRepo{}, err
	}
	expected := make([]string, len(h))
	for i, host := range h {
		expected[i] = host.expects
	}
	return gitRepo{}, fmt.Errorf("not a repository URL of a configured Git host: %s (expected %s)", repoURL, strings.Join(expected, " or "))
}

// resolve is the commit ref points at right now, the default branch's for "".
// The one place a ref becomes a commit.
func resolve(ctx context.Context, f forge, r gitRepo, ref string, meta *repoMeta) (string, error) {
	if ref == "" {
		if meta == nil {
			m, err := f.repository(ctx, r.owner, r.name)
			if err != nil {
				return "", err
			}
			meta = &m
		}
		ref = meta.DefaultBranch
	}
	return f.headCommit(ctx, r.owner, r.name, ref)
}
