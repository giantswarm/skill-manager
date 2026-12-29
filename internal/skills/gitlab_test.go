package skills

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/gitlabtest"
)

const (
	gitLabHead = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	gitLabTag  = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	// gitLabTagObject is the id of the annotated tag v1's own object.
	gitLabTagObject = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"

	publicProject   = "tools/skills"
	internalProject = "platform/shared/skills"
	privateProject  = "platform/ai/agents/skills"
	missingProject  = "platform/ai/agents/missing"
)

func gitLabFiles() map[string]string {
	return map[string]string{
		"README.md":                              "skills",
		"skills/triage/SKILL.md":                 "---\nname: triage\ndescription: Triage an alert\n---\nLook first.",
		"skills/triage/docs/how to.md":           "steps",
		"skills/triage/logo.png":                 "png",
		"skills/deploy/SKILL.md":                 "---\ndescription: Deploy\n---\n",
		"skills/deploy/nested/SKILL.md":          "---\nname: nested\n---\n",
		"plugins/ops/.claude-plugin/plugin.json": "{}",
		"plugins/pack/plugin.json":               "{}",
	}
}

func gitLabProject(visibility string) *gitlabtest.Project {
	return &gitlabtest.Project{
		Visibility: visibility, DefaultBranch: "trunk",
		Refs:    map[string]string{"trunk": gitLabHead, "release/1.x": gitLabTag, "v1": gitLabTag, gitLabTagObject: gitLabTag},
		Commits: map[string]map[string]string{gitLabHead: gitLabFiles(), gitLabTag: {"skills/old/SKILL.md": "---\nname: old\n---\n"}},
	}
}

func fakeGitLab(t *testing.T) (*gitlabtest.Server, *GitLab) {
	t.Helper()
	server := gitlabtest.New(t, map[string]*gitlabtest.Project{
		publicProject: gitLabProject(gitlabtest.Public), internalProject: gitLabProject(gitlabtest.Internal), privateProject: gitLabProject(gitlabtest.Private),
	})
	instance, err := NewGitLab(GitLabConfig{Name: "corp", URL: server.URL() + "/", HTTPClient: server.Client()})
	require.NoError(t, err)
	return server, instance
}

func gitLabDiscoverer(instance *GitLab, sources ...Source) *Discoverer {
	return New(Config{Repositories: sources, GitLab: []*GitLab{instance}, CacheTTL: time.Minute}, nil)
}

func TestNewGitLabRefusesAnAmbiguousHost(t *testing.T) {
	for _, tt := range []struct{ name, url string }{
		{"github", "https://gitlab.example.com"}, {"", "https://gitlab.example.com"}, {"Corp", "https://gitlab.example.com"}, {"a/b", "https://gitlab.example.com"},
		{"corp", ""}, {"corp", "http://gitlab.example.com"}, {"corp", "gitlab.example.com"}, {"corp", "https://user@gitlab.example.com"},
		{"corp", "https://gitlab.example.com?x"}, {"corp", "https://gitlab.example.com#x"}, {"corp", "https://gitlab.example.com/a/../b"}, {"corp", "https://github.com"},
	} {
		_, err := NewGitLab(GitLabConfig{Name: tt.name, URL: tt.url})
		assert.Error(t, err, "%+v", tt)
	}
	corp, err := NewGitLab(GitLabConfig{Name: "corp", URL: "https://GitLab.example.com:443/"})
	require.NoError(t, err)
	assert.Equal(t, "https://gitlab.example.com", corp.URL())
	assert.Equal(t, Host{Name: "corp", DisplayName: "GitLab (gitlab.example.com)"}, corp.Host())
	below, err := NewGitLab(GitLabConfig{Name: "below", URL: "https://gitlab.example.com/gitlab"})
	require.NoError(t, err)
	assert.True(t, corp.Overlaps(below))
	port, err := NewGitLab(GitLabConfig{Name: "port", URL: "https://gitlab.example.com:8443"})
	require.NoError(t, err)
	assert.False(t, corp.Overlaps(port))
}

// GitLab redirects a clone of the URL without .git; github.com does not, and
// its URLs stay as written.
func TestCloneURL(t *testing.T) {
	corp, err := NewGitLab(GitLabConfig{Name: "corp", URL: "https://gitlab.example.com:8443"})
	require.NoError(t, err)
	d := gitLabDiscoverer(corp)
	for in, want := range map[string]string{
		"https://gitlab.example.com:8443/a/b/project":      "https://gitlab.example.com:8443/a/b/project.git",
		"https://GitLab.example.com:8443/a/b/project.git/": "https://gitlab.example.com:8443/a/b/project.git",
		"https://github.com/giantswarm/agent-skills":       "https://github.com/giantswarm/agent-skills",
		"https://github.com/Giantswarm/agent-skills.git":   "https://github.com/Giantswarm/agent-skills.git",
	} {
		assert.Equal(t, want, d.CloneURL(in), in)
	}
}

// A GitLab URL names a project of any depth and nothing below or beside it.
func TestGitLabRepositoryURLs(t *testing.T) {
	corp, err := NewGitLab(GitLabConfig{Name: "corp", URL: "https://gitlab.example.com"})
	require.NoError(t, err)
	deep, err := NewGitLab(GitLabConfig{Name: "deep", URL: "https://git.example.com:8443/gitlab"})
	require.NoError(t, err)
	h := newHosts(newGitHub("", nil, nil), []*GitLab{corp, deep})

	for in, want := range map[string]string{
		"https://gitlab.example.com/group/project":                 "https://gitlab.example.com/group/project",
		"https://GITLAB.example.com:443/a/b/c/d/project.git":       "https://gitlab.example.com/a/b/c/d/project",
		" https://gitlab.example.com/Group/sub_group/my.project/ ": "https://gitlab.example.com/Group/sub_group/my.project",
		"https://git.example.com:8443/gitlab/group/project":        "https://git.example.com:8443/gitlab/group/project",
		"https://github.com/giantswarm/agent-skills.git":           "https://github.com/giantswarm/agent-skills",
	} {
		r, err := h.find(in)
		if assert.NoError(t, err, in) {
			assert.Equal(t, want, r.url())
		}
	}
	for _, bad := range []string{
		"https://gitlab.example.com/project", "https://gitlab.example.com/", "https://gitlab.example.com",
		"http://gitlab.example.com/group/project", "https://gitlab.example.com:8443/group/project", "https://gitlab.example.com.evil.com/group/project",
		"https://user:pass@gitlab.example.com/group/project", "https://gitlab.example.com@evil.com/group/project",
		"https://gitlab.example.com/group/../project", "https://gitlab.example.com/group/./project", "https://gitlab.example.com/group//project",
		"https://gitlab.example.com/group/%2e%2e/project", "https://gitlab.example.com/group%2Fsub/project", `https://gitlab.example.com/group\project`,
		"https://gitlab.example.com/group/project?ref=x", "https://gitlab.example.com/group/project#x", "https://gitlab.example.com/group/project?",
		"https://gitlab.example.com/group/project/-/tree/main", "https://gitlab.example.com/group/my project",
		"https://git.example.com:8443/group/project", "https://git.example.com:8443/gitlabx/group/project", "https://git.example.com/gitlab/group/project",
		"https://gitlab.com/group/project", "git@gitlab.example.com:group/project.git", "ssh://git@gitlab.example.com/group/project",
	} {
		_, err := h.find(bad)
		assert.Error(t, err, bad)
	}
}

func TestSameRepositoryAcrossSpellings(t *testing.T) {
	assert.True(t, SameRepository("https://GitLab.example.com:443/Group/Sub/skills.git", "https://gitlab.example.com/group/sub/skills/"))
	assert.False(t, SameRepository("https://gitlab.example.com/group/skills", "https://gitlab.example.com:8443/group/skills"))
	_, err := ParseSources(`["https://gitlab.example.com/group/sub/skills","https://gitlab.example.com/Group/sub/skills.git"]`)
	assert.ErrorContains(t, err, "configured twice")
}

func skillPaths(repo Repository) []string {
	out := []string{}
	for _, s := range repo.Skills {
		out = append(out, s.Path)
	}
	return out
}

var wantGitLabSkills = []string{"skills/deploy", "skills/deploy/nested", "skills/triage"}

// A project everyone can read is listed, read and pinned as a GitHub
// repository is, without a credential.
func TestPublicGitLabProjectIsReadWithoutACredential(t *testing.T) {
	server, instance := fakeGitLab(t)
	url := server.URL() + "/" + publicProject
	d := gitLabDiscoverer(instance, Source{URL: url + ".git"})
	r := NewResolver("http://github.invalid", nil, nil, nil).WithGitLab([]*GitLab{instance})

	res, err := d.List(t.Context(), "", "", false)
	require.NoError(t, err)
	repo := res.Repositories[0]
	require.Empty(t, repo.Error)
	assert.Equal(t, url, repo.RepoURL)
	assert.Equal(t, "trunk", repo.Ref)
	assert.Equal(t, gitLabHead, repo.Commit)
	assert.False(t, repo.Private)
	assert.Equal(t, wantGitLabSkills, skillPaths(repo))
	assert.Equal(t, "Triage an alert", repo.Skills[2].Description)
	assert.Equal(t, []Plugin{{Name: "ops", Path: "plugins/ops", Format: FormatClaudeCode, Skills: []PluginSkill{}}, {Name: "pack", Path: "plugins/pack", Format: FormatAgentPlugins, Skills: []PluginSkill{}}}, repo.Plugins)

	require.NoError(t, r.RequireReadable(t.Context(), url))
	requireGitLabPins(t, r, url)
	requireGitLabContent(t, d, url)

	head, err := d.Head(t.Context(), Source{URL: url, Ref: "release/1.x"})
	require.NoError(t, err)
	assert.Equal(t, Head{Commit: gitLabTag}, head)
	for _, request := range server.Requests() {
		assert.Empty(t, request.Token)
	}
}

type gitPins interface {
	GitHead(ctx context.Context, repoURL, ref string) (string, error)
	ClaudeFormatPlugin(ctx context.Context, repoURL, commit, path string) (bool, error)
	PathExists(ctx context.Context, repoURL, commit, path string) (bool, error)
	CommitExists(ctx context.Context, repoURL, commit string) error
}

// requireGitLabPins checks refs, paths and commits as GitHub's are.
func requireGitLabPins(t *testing.T, r gitPins, url string) {
	t.Helper()
	ctx := t.Context()
	for ref, want := range map[string]string{"": gitLabHead, "trunk": gitLabHead, "release/1.x": gitLabTag, "v1": gitLabTag, gitLabTag: gitLabTag} {
		got, err := r.GitHead(ctx, url, ref)
		require.NoError(t, err, ref)
		assert.Equal(t, want, got, "ref %q", ref)
	}
	_, err := r.GitHead(ctx, url, "nope")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, err, ErrUnresolvable)
	_, err = r.GitHead(ctx, url, "../../other/repository")
	require.Error(t, err)

	require.NoError(t, r.CommitExists(ctx, url, gitLabHead))
	require.ErrorIs(t, r.CommitExists(ctx, url, strings.Repeat("d", 40)), ErrNotFound)
	require.ErrorIs(t, r.CommitExists(ctx, url, gitLabTagObject), ErrNotFound, "a tag object is no commit")
	require.ErrorIs(t, r.CommitExists(ctx, url, strings.Repeat("d", 64)), ErrNotFound)

	for path, want := range map[string]bool{"": true, "skills": true, "/skills/triage/": true, "skills/triage/SKILL.md": true, "skills/triage/docs/how to.md": true, "gone": false, "skills/tri": false} {
		got, err := r.PathExists(ctx, url, gitLabHead, path)
		require.NoError(t, err, path)
		assert.Equal(t, want, got, "path %q", path)
	}
	_, err = r.PathExists(ctx, url, gitLabTagObject, "skills")
	require.ErrorIs(t, err, ErrNotFound, "a tag object is no commit, with a path neither")
	for path, want := range map[string]bool{"plugins/ops": true, "plugins/pack": false, "skills": false} {
		got, err := r.ClaudeFormatPlugin(ctx, url, gitLabHead, path)
		require.NoError(t, err, path)
		assert.Equal(t, want, got, path)
	}
}

type contentReads interface {
	Skill(ctx context.Context, repoURL, commit, dir string) (*SkillContent, error)
	SkillFile(ctx context.Context, repoURL, commit, dir, file string) (*FileContent, error)
}

func requireGitLabContent(t *testing.T, r contentReads, url string) {
	t.Helper()
	ctx := t.Context()
	skill, err := r.Skill(ctx, url, gitLabHead, "skills/triage")
	require.NoError(t, err)
	assert.Equal(t, "triage", skill.Name)
	assert.Equal(t, "Look first.", skill.Instructions)
	assert.Equal(t, url, skill.RepoURL)
	files := gitLabFiles()
	want := []File{}
	for _, name := range []string{"SKILL.md", "docs/how to.md", "logo.png"} {
		content := files["skills/triage/"+name]
		want = append(want, File{Path: name, Size: int64(len(content)), SHA: gitlabtest.BlobID(content)})
	}
	assert.Equal(t, want, skill.Files, "with sizes, which GitLab's tree does not have")

	file, err := r.SkillFile(ctx, url, gitLabHead, "skills/triage", "docs/how to.md")
	require.NoError(t, err)
	require.NotNil(t, file.Content)
	assert.Equal(t, "steps", *file.Content)
	image, err := r.SkillFile(ctx, url, gitLabHead, "skills/triage", "logo.png")
	require.NoError(t, err)
	assert.True(t, image.Binary)
	assert.Nil(t, image.Content)

	_, err = r.Skill(ctx, url, gitLabHead, "skills/none")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = r.SkillFile(ctx, url, gitLabHead, "skills/triage", "../deploy/SKILL.md")
	require.ErrorIs(t, err, ErrNotFound)
}

// Without a credential an internal, a private and a missing project are the
// same to everyone: not public.
func TestGitLabProjectThePublicCannotReadIsNotTold(t *testing.T) {
	server, instance := fakeGitLab(t)
	d := gitLabDiscoverer(instance)
	r := NewResolver("http://github.invalid", nil, nil, nil).WithGitLab([]*GitLab{instance})
	hidden := gitLabProject(gitlabtest.Public)
	hidden.CodeHidden = true
	server.Projects["platform/hidden"] = hidden

	for _, project := range []string{internalProject, privateProject, missingProject, "platform/hidden"} {
		url := server.URL() + "/" + project
		err := r.RequireReadable(t.Context(), url)
		require.ErrorIs(t, err, ErrNotReadable, project)
		require.NotErrorIs(t, err, ErrNotFound, project)
		assert.EqualError(t, err, "skill repository not readable: "+url+" does not exist or is not public")

		head, err := d.Head(t.Context(), Source{URL: url})
		require.NoError(t, err)
		assert.Equal(t, Head{Private: true}, head, project)
		res, err := d.List(t.Context(), url, "", false)
		require.NoError(t, err)
		repo := res.Repositories[0]
		repo.FetchedAt = nil
		assert.Equal(t, Repository{RepoURL: url, Private: true, Skills: []Skill{}, Plugins: []Plugin{}}, repo, project)
	}

	// The answers above are cached: another spelling gets its own back, as it
	// does for a project that does not exist.
	for _, project := range []string{internalProject, missingProject} {
		url := server.URL() + "/" + strings.ToUpper(project)
		assert.EqualError(t, r.RequireReadable(t.Context(), url), "skill repository not readable: "+url+" does not exist or is not public")
	}

	server.Status(http.StatusBadGateway)
	err := r.RequireReadable(t.Context(), server.URL()+"/platform/other")
	require.ErrorIs(t, err, ErrUpstream, "a GitLab that fails is no refusal")
	server.Status(http.StatusTooManyRequests)
	err = r.RequireReadable(t.Context(), server.URL()+"/platform/other")
	require.ErrorIs(t, err, ErrUpstream)
}

func open(t *testing.T, d *Discoverer, url, token string) *Access {
	t.Helper()
	access, err := d.Open(t.Context(), url, token)
	require.NoError(t, err)
	require.NotNil(t, access)
	return access
}

// A user reads an internal or private project in nested groups with their own
// token, and everything they could do with a public one.
func TestAccessReadsAProjectAsTheUser(t *testing.T) {
	server, instance := fakeGitLab(t)
	d := gitLabDiscoverer(instance)
	for project, token := range map[string]string{privateProject: gitlabtest.Alice, internalProject: gitlabtest.Bob} {
		url := server.URL() + "/" + project
		access := open(t, d, url, token)
		repo := access.List(t.Context(), Source{URL: url, ReadOnly: true}, false)
		require.Empty(t, repo.Error)
		assert.Equal(t, wantGitLabSkills, skillPaths(repo))
		assert.Equal(t, []any{true, true, gitLabHead, "trunk"}, []any{repo.Private, repo.ReadOnly, repo.Commit, repo.Ref})
		narrowed := access.List(t.Context(), Source{URL: url, Ref: "v1", Path: "skills"}, false)
		assert.Equal(t, []string{"skills/old"}, skillPaths(narrowed))
		assert.ErrorContains(t, failure(access.List(t.Context(), Source{URL: url, Path: "none"}, false)), "does not exist")
		assert.ErrorContains(t, failure(access.List(t.Context(), Source{URL: url, Ref: "none"}, false)), "could not be resolved")
		requireGitLabPins(t, access, url)
		requireGitLabContent(t, access, url)
		for _, request := range server.Requests() {
			assert.Equal(t, token, request.Token, "%s %s", request.Method, request.Path)
			assert.True(t, strings.HasPrefix(request.Path, "/gitlab/api/v4/projects/"+strings.ReplaceAll(project, "/", "%2F")), request.Path)
		}
	}
}

func failure(repo Repository) error { return fmt.Errorf("%s", repo.Error) }

// Someone without access gets the same answer for a private project and for
// one that does not exist, whatever others read of it before.
func TestOpenRefusesAPrivateProjectLikeAMissingOne(t *testing.T) {
	server, instance := fakeGitLab(t)
	d := gitLabDiscoverer(instance)
	private := server.URL() + "/" + privateProject
	alice := open(t, d, private, gitlabtest.Alice)
	require.Len(t, alice.List(t.Context(), Source{URL: private}, false).Skills, 3)
	_, err := alice.Skill(t.Context(), private, gitLabHead, "skills/triage")
	require.NoError(t, err)

	hidden := gitLabProject(gitlabtest.Internal)
	hidden.CodeHidden = true
	server.Projects["platform/hidden"] = hidden
	for _, project := range []string{privateProject, missingProject, "platform/hidden"} {
		url := server.URL() + "/" + project
		access, err := d.Open(t.Context(), url, gitlabtest.Bob)
		require.Nil(t, access)
		require.ErrorIs(t, err, ErrNotFound)
		require.NotErrorIs(t, err, ErrNotReadable, "a refusal would say that there is a project")
		assert.EqualError(t, err, "unresolvable skill reference: not found: "+url+" does not exist or you cannot read it")
	}

	// The shared, anonymous reads never answer from what Alice read.
	_, err = d.Skill(t.Context(), private, gitLabHead, "skills/triage")
	require.ErrorIs(t, err, ErrNotFound)

	_, err = d.Open(t.Context(), private, gitlabtest.Revoked)
	require.ErrorIs(t, err, ErrUserAccessTokenRefused)
	assert.NotContains(t, err.Error(), gitlabtest.Revoked)
	_, err = d.Open(t.Context(), private, "")
	require.ErrorIs(t, err, ErrNotReadable)
	server.Status(http.StatusServiceUnavailable)
	_, err = d.Open(t.Context(), private, gitlabtest.Alice)
	require.ErrorIs(t, err, ErrUpstream)
	require.NotErrorIs(t, err, ErrNotFound)
}

// What one user read is reused for another only after GitLab let that one
// read the repository in the same call.
func TestAccessReusesReadsByCommitOnly(t *testing.T) {
	server, instance := fakeGitLab(t)
	d := gitLabDiscoverer(instance)
	url := server.URL() + "/" + internalProject
	src := Source{URL: url}
	alice := open(t, d, url, gitlabtest.Alice)
	require.Len(t, alice.List(t.Context(), src, false).Skills, 3)
	_, err := alice.Skill(t.Context(), url, gitLabHead, "skills/triage")
	require.NoError(t, err)
	_, err = alice.Skill(t.Context(), url, gitLabHead, "skills/none")
	require.ErrorIs(t, err, ErrNotFound)
	server.Requests()

	bob := open(t, d, url, gitlabtest.Bob)
	assert.Len(t, bob.List(t.Context(), src, false).Skills, 3)
	_, err = bob.Skill(t.Context(), url, gitLabHead, "skills/triage")
	require.NoError(t, err)
	for _, request := range server.Requests() {
		assert.Equal(t, gitlabtest.Bob, request.Token)
		assert.NotContains(t, request.Path, "/tree", "the listing of the commit is reused")
		assert.NotContains(t, request.Path, "/files/", "the skill at the commit is reused")
	}

	server.Projects[internalProject].Commits[gitLabHead]["skills/none/SKILL.md"] = "---\nname: none\n---\n"
	_, err = bob.Skill(t.Context(), url, gitLabHead, "skills/none")
	require.NoError(t, err, "a miss is not kept")

	server.Projects[internalProject].Visibility = gitlabtest.Private
	_, err = d.Open(t.Context(), url, gitlabtest.Bob)
	require.ErrorIs(t, err, ErrNotFound, "lost access shows on the next call")
}

func TestAccessIsBoundToItsRepository(t *testing.T) {
	server, instance := fakeGitLab(t)
	d := gitLabDiscoverer(instance)
	access := open(t, d, server.URL()+"/"+privateProject, gitlabtest.Alice)
	server.Requests()
	for _, other := range []string{server.URL() + "/" + internalProject, "https://github.com/giantswarm/agent-skills", "https://gitlab.com/x/y"} {
		_, err := access.GitHead(t.Context(), other, "")
		require.ErrorIs(t, err, ErrUnresolvable, other)
		_, err = access.PathExists(t.Context(), other, gitLabHead, "skills")
		require.ErrorIs(t, err, ErrUnresolvable, other)
		_, err = access.ClaudeFormatPlugin(t.Context(), other, gitLabHead, "skills")
		require.ErrorIs(t, err, ErrUnresolvable, other)
		require.ErrorIs(t, access.CommitExists(t.Context(), other, gitLabHead), ErrUnresolvable, other)
		_, err = access.Skill(t.Context(), other, gitLabHead, "skills/triage")
		require.ErrorIs(t, err, ErrUnresolvable, other)
		_, err = access.SkillFile(t.Context(), other, gitLabHead, "skills/triage", "SKILL.md")
		require.ErrorIs(t, err, ErrUnresolvable, other)
		assert.NotEmpty(t, access.List(t.Context(), Source{URL: other}, false).Error, other)
	}
	assert.Empty(t, server.Requests())
}

// A URL of no configured host is refused before any request, and a token
// never follows a redirect.
func TestTokensReachTheirOwnHostOnly(t *testing.T) {
	server, instance := fakeGitLab(t)
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("a request reached another host: %s", r.URL)
	}))
	t.Cleanup(elsewhere.Close)
	d := gitLabDiscoverer(instance)
	r := NewResolver(elsewhere.URL, StaticToken("github-token"), elsewhere.Client(), nil).WithGitLab([]*GitLab{instance})

	unknown := elsewhere.URL + "/platform/skills"
	_, err := d.Open(t.Context(), unknown, gitlabtest.Alice)
	require.ErrorIs(t, err, ErrUnresolvable)
	_, err = d.List(t.Context(), unknown, "", false)
	require.ErrorContains(t, err, "not a repository URL of a configured Git host")
	require.ErrorIs(t, r.RequireReadable(t.Context(), unknown), ErrUnresolvable)
	require.ErrorIs(t, r.RequireReadableAs(t.Context(), unknown, gitlabtest.Alice), ErrUnresolvable)
	assert.Equal(t, Host{}, d.Host(unknown))

	private := server.URL() + "/" + privateProject
	access := open(t, d, private, gitlabtest.Alice)
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect} {
		server.Answer(func(w http.ResponseWriter, r *http.Request) bool {
			http.Redirect(w, r, elsewhere.URL+"/moved", status)
			return true
		})
		_, err = d.Open(t.Context(), private, gitlabtest.Alice)
		require.ErrorIs(t, err, ErrUpstream)
		require.ErrorContains(t, err, "redirect")
		_, err = access.SkillFile(t.Context(), private, gitLabHead, "skills/triage", "SKILL.md")
		require.ErrorIs(t, err, ErrUpstream)
		require.ErrorIs(t, r.RequireReadable(t.Context(), private), ErrUpstream)
	}
}

// A listing that lost a file to a failed read is shown and read again, not
// kept for the commit.
// A read that failed for one user, at their rate limit, is not the listing of
// the others.
func TestAccessKeepsAFailedReadToItsUser(t *testing.T) {
	server, instance := fakeGitLab(t)
	d := gitLabDiscoverer(instance)
	url := server.URL() + "/" + internalProject
	server.Answer(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "Bearer "+gitlabtest.Alice && strings.Contains(r.URL.Path, "/files/") {
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		return false
	})
	alice := open(t, d, url, gitlabtest.Alice)
	first := alice.List(t.Context(), Source{URL: url}, false)
	assert.True(t, first.Truncated)
	assert.Empty(t, first.Skills)

	bob := open(t, d, url, gitlabtest.Bob).List(t.Context(), Source{URL: url}, false)
	assert.False(t, bob.Truncated)
	assert.Len(t, bob.Skills, 3)
	assert.Len(t, alice.List(t.Context(), Source{URL: url}, false).Skills, 3, "a whole listing is everyone's who can read the project")
}

// GitLab before 17.7 answers an empty list for a directory that does not
// exist; a skill there is refused all the same.
func TestGitLabBefore177HasNoMissingDirectories(t *testing.T) {
	server, instance := fakeGitLab(t)
	server.EmptyTrees = true
	url := server.URL() + "/" + privateProject
	requireGitLabPins(t, open(t, gitLabDiscoverer(instance), url, gitlabtest.Alice), url)
}

func TestAccessReadsATruncatedListingAgain(t *testing.T) {
	server, instance := fakeGitLab(t)
	d := gitLabDiscoverer(instance)
	url := server.URL() + "/" + privateProject
	server.Answer(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "skills/triage/SKILL.md") {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	})
	access := open(t, d, url, gitlabtest.Alice)
	first := access.List(t.Context(), Source{URL: url}, false)
	assert.True(t, first.Truncated)
	assert.Len(t, first.Skills, 2)
	server.Answer(nil)
	assert.True(t, access.List(t.Context(), Source{URL: url}, false).Truncated, "reused for the cache TTL")
	again := access.List(t.Context(), Source{URL: url}, true)
	assert.False(t, again.Truncated)
	assert.Len(t, again.Skills, 3)
}

// A tree past the bound is truncated, and the files past the listed ones are
// sized when they are read.
func TestGitLabBounds(t *testing.T) {
	server, instance := fakeGitLab(t)
	project := server.Projects[publicProject]
	files := map[string]string{"skills/big/SKILL.md": "---\nname: big\n---\n", "skills/big/huge.txt": strings.Repeat("x", MaxInlineFileBytes+1)}
	for i := range MaxSkillFiles + 50 {
		files[fmt.Sprintf("skills/big/files/%03d.txt", i)] = fmt.Sprint(i)
	}
	project.Commits[gitLabHead] = files
	url := server.URL() + "/" + publicProject
	d := gitLabDiscoverer(instance)

	skill, err := d.Skill(t.Context(), url, gitLabHead, "skills/big")
	require.NoError(t, err)
	assert.Len(t, skill.Files, MaxSkillFiles)
	assert.True(t, skill.FilesTruncated)
	server.Requests()
	last, err := d.SkillFile(t.Context(), url, gitLabHead, "skills/big", "files/249.txt")
	require.NoError(t, err)
	assert.EqualValues(t, 3, last.Size)
	assert.Equal(t, "249", *last.Content)
	assert.Len(t, server.Requests(), 2, "its size and its content")
	huge, err := d.SkillFile(t.Context(), url, gitLabHead, "skills/big", "huge.txt")
	require.NoError(t, err)
	assert.True(t, huge.Truncated)
	assert.Nil(t, huge.Content)
	requests := server.Requests()
	require.Len(t, requests, 1)
	assert.Equal(t, http.MethodHead, requests[0].Method, "a large file is not transferred")

	defer func(limit int) { maxTreeEntries = limit }(maxTreeEntries)
	maxTreeEntries = 120
	res, err := d.List(t.Context(), url, "", true)
	require.NoError(t, err)
	assert.True(t, res.Repositories[0].Truncated)
}

func TestGitLabAnswerIsBounded(t *testing.T) {
	server, instance := fakeGitLab(t)
	project := server.Projects[publicProject]
	url := server.URL() + "/" + publicProject
	d := gitLabDiscoverer(instance)
	project.Commits[gitLabHead]["skills/triage/SKILL.md"] = strings.Repeat("x", maxAnswerBytes)
	_, err := d.Skill(t.Context(), url, gitLabHead, "skills/triage")
	require.NoError(t, err, "an answer of exactly the bound is whole")
	project.Commits[gitLabTag]["skills/old/SKILL.md"] = strings.Repeat("x", maxAnswerBytes+1)
	_, err = d.Skill(t.Context(), url, gitLabTag, "skills/old")
	require.ErrorIs(t, err, ErrUpstream)
	require.ErrorContains(t, err, "larger than")
}
