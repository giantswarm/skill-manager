package catalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/gitlabtest"
	"github.com/giantswarm/skill-manager/internal/skills"
)

const (
	head    = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	private = "platform/ai/agents/skills"
	missing = "platform/ai/agents/missing"
	public  = "tools/skills"
)

// person is the caller: their token at the GitLab host, "" before they
// connected it.
type person struct {
	token string
	asked int
}

func (p *person) grant(context.Context) (catalog.UserAccessToken, error) {
	p.asked++
	ask := func(context.Context) error {
		return &catalog.ErrGrantRequired{App: "corp", Reason: "connect it", ConnectURL: "https://skill-manager.example/connect/corp"}
	}
	if p.token == "" {
		return catalog.UserAccessToken{}, ask(context.Background())
	}
	return catalog.UserAccessToken{Value: p.token, Refused: ask}, nil
}

type fixture struct {
	gitlab *gitlabtest.Server
	person *person
	svc    *catalog.Service
}

func (f fixture) url(project string) string { return f.gitlab.URL() + "/" + project }

// newFixture serves the sources' projects from a GitLab host; without a
// person the host has no OAuth client.
func newFixture(t *testing.T, p *person, projects ...string) fixture {
	t.Helper()
	project := func(visibility string) *gitlabtest.Project {
		return &gitlabtest.Project{Visibility: visibility, Refs: map[string]string{"main": head}, Commits: map[string]map[string]string{head: {
			"skills/triage/SKILL.md":                 "---\nname: triage\n---\nLook first.",
			"plugins/ops/.claude-plugin/plugin.json": "{}",
		}}}
	}
	gitlab := gitlabtest.New(t, map[string]*gitlabtest.Project{public: project(gitlabtest.Public), private: project(gitlabtest.Private)})
	instance, err := skills.NewGitLab(skills.GitLabConfig{Name: "corp", URL: gitlab.URL(), HTTPClient: gitlab.Client()})
	require.NoError(t, err)
	instances := []*skills.GitLab{instance}
	sources := make([]skills.Source, len(projects))
	for i, path := range projects {
		// "<project>#<ref>:<path>" is a source of a part of a project.
		path, at, _ := strings.Cut(path, "#")
		ref, dir, _ := strings.Cut(at, ":")
		sources[i] = skills.Source{URL: gitlab.URL() + "/" + path, Ref: ref, Path: dir}
	}
	svc := catalog.New(skills.New(skills.Config{Repositories: sources, GitLab: instances}, nil), skills.NewResolver("http://github.invalid", nil, nil, nil).WithGitLab(instances))
	if p != nil {
		svc.WithGrant(instance.Host(), catalog.Grant{App: "corp", Token: p.grant})
	}
	return fixture{gitlab: gitlab, person: p, svc: svc}
}

func pin(url string) catalog.Request {
	return catalog.Request{
		Skills:  []catalog.Item{{Name: "triage", Path: "skills/triage", Git: &catalog.Git{URL: url}}, {Name: "again", Path: "skills/triage", Git: &catalog.Git{URL: url, Commit: head}}},
		Plugins: []catalog.Item{{Path: "plugins/ops", Git: &catalog.Git{URL: url, Ref: "main"}}},
	}
}

// A person who can read a private project in nested groups lists, reads and
// pins its skills.
func TestPersonWithAccessListsReadsAndPins(t *testing.T) {
	f := newFixture(t, &person{token: gitlabtest.Alice}, public, private)
	ctx := t.Context()

	listing, err := f.svc.List(ctx, "", false)
	require.NoError(t, err)
	require.Len(t, listing.Repositories, 2)
	assert.Equal(t, catalog.Withheld{}, listing.Withheld)
	repo := listing.Repositories[1]
	assert.Equal(t, []any{f.url(private), head, "main", true, ""}, []any{repo.RepoURL, repo.Commit, repo.Ref, repo.Private, repo.Error})
	require.Len(t, repo.Skills, 1)
	assert.Equal(t, "triage", repo.Skills[0].Name)

	sources, withheld, err := f.svc.Sources(ctx)
	require.NoError(t, err)
	assert.Equal(t, []catalog.Source{{URL: f.url(public), Commit: head}, {URL: f.url(private), Commit: head}}, sources)
	assert.Equal(t, catalog.Withheld{}, withheld)

	skill, err := f.svc.Skill(ctx, f.url(private), head, "skills/triage")
	require.NoError(t, err)
	assert.Equal(t, "Look first.", skill.Instructions)
	file, err := f.svc.SkillFile(ctx, f.url(private), head, "skills/triage", "SKILL.md")
	require.NoError(t, err)
	assert.NotNil(t, file.Content)

	f.person.asked = 0
	pinned, err := f.svc.Resolve(ctx, pin(f.url(private)))
	require.NoError(t, err)
	claude := true
	git := &catalog.Git{URL: f.url(private) + ".git", Commit: head}
	assert.Equal(t, &catalog.Request{
		Skills:  []catalog.Item{{Name: "triage", Path: "skills/triage", Git: git}, {Name: "again", Path: "skills/triage", Git: git}},
		Plugins: []catalog.Item{{Path: "plugins/ops", Git: git, ClaudeFormat: &claude}},
	}, pinned)
	assert.Equal(t, 1, f.person.asked, "one grant read a call")

	_, err = f.svc.Resolve(ctx, catalog.Request{Skills: []catalog.Item{{Path: "skills/none", Git: &catalog.Git{URL: f.url(private)}}}})
	require.ErrorIs(t, err, catalog.ErrNotFound)
}

// answers is everything a caller learns of project, with its URL taken out.
func answers(t *testing.T, f fixture, project string) string {
	t.Helper()
	ctx := t.Context()
	url := f.url(project)
	listing, err := f.svc.List(ctx, url, true)
	require.NoError(t, err)
	for i := range listing.Repositories {
		listing.Repositories[i].FetchedAt = nil
	}
	named, err := json.Marshal(listing)
	require.NoError(t, err)
	out := []string{string(named)}
	_, resolveErr := f.svc.Resolve(ctx, pin(url))
	_, refErr := f.svc.Resolve(ctx, catalog.Request{Skills: []catalog.Item{{Git: &catalog.Git{URL: url, Ref: "none"}}}})
	_, skillErr := f.svc.Skill(ctx, url, head, "skills/triage")
	_, fileErr := f.svc.SkillFile(ctx, url, head, "skills/triage", "SKILL.md")
	for _, err := range []error{resolveErr, refErr, skillErr, fileErr} {
		require.Error(t, err)
		out = append(out, err.Error())
	}
	return strings.ReplaceAll(strings.Join(out, "\n"), url, "<url>")
}

// Someone without access learns nothing that tells a private project from one
// that does not exist, also after another person read it, whether it is a
// configured source or a URL they name.
func TestPersonWithoutAccessCannotTellAPrivateProject(t *testing.T) {
	for name, tt := range map[string]struct {
		person *person
		want   error
	}{
		"connected, no member": {person: &person{token: gitlabtest.Bob}, want: catalog.ErrNotFound},
		"not connected":        {person: &person{}},
		"no OAuth client":      {want: catalog.ErrForbidden},
	} {
		for _, configured := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", configured", false: ", named"}[configured], func(t *testing.T) {
				var sources []string
				if configured {
					sources = []string{private, missing}
				}
				f := newFixture(t, tt.person, sources...)
				if tt.person != nil {
					// Alice read it first.
					token := tt.person.token
					tt.person.token = gitlabtest.Alice
					_, err := f.svc.Resolve(t.Context(), pin(f.url(private)))
					require.NoError(t, err)
					_, err = f.svc.List(t.Context(), f.url(private), false)
					require.NoError(t, err)
					tt.person.token = token
				}
				got := answers(t, f, private)
				assert.Equal(t, answers(t, f, missing), got)
				assert.NotContains(t, got, head)
				_, err := f.svc.Resolve(t.Context(), pin(f.url(private)))
				if tt.want != nil {
					require.ErrorIs(t, err, tt.want)
					return
				}
				required, ok := errors.AsType[*catalog.ErrGrantRequired](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, "corp", required.Host)
			})
		}
	}
}

// Nor do they learn that a private project is one of the configured sources,
// which would tell that it exists: it answers like a missing project no
// source names.
func TestPersonWithoutAccessCannotTellAConfiguredProject(t *testing.T) {
	for name, p := range map[string]*person{
		"connected, no member": {token: gitlabtest.Bob},
		"not connected":        {},
		"no OAuth client":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, p, private)
			assert.Equal(t, answers(t, f, missing), answers(t, f, private))
			listing, err := f.svc.List(t.Context(), f.url(private), false)
			require.NoError(t, err)
			require.Len(t, listing.Repositories, 1)
			assert.Nil(t, listing.Repositories[0].FetchedAt, "when it was read tells that somebody read it")
		})
	}
}

// Neither the number of answers nor the spelling of the URL tells that the
// named project is configured, here twice and in another spelling.
func TestNamedProjectIsAnsweredAsNamed(t *testing.T) {
	for name, p := range map[string]*person{"connected, no member": {token: gitlabtest.Bob}, "not connected": {}, "no OAuth client": nil} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, p, private+"#main:skills", private+"#main:plugins")
			for _, spell := range []func(string) string{
				func(url string) string { return url },
				func(url string) string { return url + ".git" },
				func(url string) string { return strings.Replace(url, "platform/", "Platform/", 1) },
			} {
				named := func(project string) string {
					url := spell(f.url(project))
					listing, err := f.svc.List(t.Context(), url, true)
					require.NoError(t, err)
					require.Len(t, listing.Repositories, 1)
					assert.Equal(t, url, listing.Repositories[0].RepoURL)
					answer, err := json.Marshal(listing)
					require.NoError(t, err)
					return strings.ReplaceAll(string(answer), url, "<url>")
				}
				assert.Equal(t, named(missing), named(private))
			}
		})
	}
	f := newFixture(t, &person{token: gitlabtest.Alice}, private+"#main:skills", private+"#main:plugins")
	listing, err := f.svc.List(t.Context(), f.url(private), false)
	require.NoError(t, err)
	assert.Len(t, listing.Repositories, 2, "a member sees both sources")
}

// A project the caller can read that no source holds is refused by name.
func TestContentOfAReadableProjectOutsideTheSources(t *testing.T) {
	f := newFixture(t, &person{token: gitlabtest.Alice})
	for _, project := range []string{public, private} {
		_, err := f.svc.Skill(t.Context(), f.url(project), head, "skills/triage")
		require.ErrorIs(t, err, catalog.ErrInvalid)
		assert.Contains(t, err.Error(), "is in no configured skill source")
	}
}

// A listing withholds the sources the caller cannot read without their URLs,
// and never asks for the grant.
func TestListingWithholdsGitLabSources(t *testing.T) {
	f := newFixture(t, &person{}, public, private, missing)
	display := "GitLab (" + strings.TrimPrefix(f.gitlab.URL(), "https://") + ")"
	check := func(want catalog.Withheld) {
		t.Helper()
		listing, err := f.svc.List(t.Context(), "", false)
		require.NoError(t, err)
		require.Len(t, listing.Repositories, 1)
		assert.Equal(t, f.url(public), listing.Repositories[0].RepoURL)
		assert.Equal(t, want, listing.Withheld)
		sources, withheld, err := f.svc.Sources(t.Context())
		require.NoError(t, err)
		require.Len(t, sources, 1)
		assert.Equal(t, want, withheld)
	}
	check(catalog.Withheld{Partial: true, Withheld: 2, GrantRequired: &catalog.GrantHint{App: "corp"}, Note: "Connect " + display + " to see private skills."})
	f.person.token = gitlabtest.Bob
	check(catalog.Withheld{Partial: true, Withheld: 2, Note: "Some private skill sources are not shown: you cannot read them on " + display + "."})
	f.person.token = gitlabtest.Revoked
	check(catalog.Withheld{Partial: true, Withheld: 2, GrantRequired: &catalog.GrantHint{App: "corp"}, Note: "Connect " + display + " to see private skills."})
}

// While GitLab fails nobody can say which sources are public: they are
// withheld, and a named one gets the answer of a missing one.
func TestFailingGitLabTellsNoSource(t *testing.T) {
	f := newFixture(t, &person{token: gitlabtest.Bob}, private)
	f.gitlab.Status(http.StatusBadGateway)
	listing, err := f.svc.List(t.Context(), "", false)
	require.NoError(t, err)
	assert.Empty(t, listing.Repositories)
	assert.Equal(t, 1, listing.Withheld.Withheld)
	sources, withheld, err := f.svc.Sources(t.Context())
	require.NoError(t, err)
	assert.Empty(t, sources)
	assert.Equal(t, 1, withheld.Withheld)
	_, err = f.svc.Resolve(t.Context(), pin(f.url(private)))
	require.ErrorIs(t, err, catalog.ErrUpstream)
}

// A person without a grant is told, of any project they name that is not
// public, that connecting may show it.
func TestNamedProjectHintsAtConnecting(t *testing.T) {
	f := newFixture(t, &person{})
	for _, project := range []string{private, missing} {
		listing, err := f.svc.List(t.Context(), f.url(project), false)
		require.NoError(t, err)
		require.Len(t, listing.Repositories, 1)
		assert.Contains(t, listing.Repositories[0].Error, "does not exist or is not public; connect GitLab (")
	}
}

// A refused token asks again at its own host.
func TestRefusedTokenAsksAtItsHost(t *testing.T) {
	f := newFixture(t, &person{token: gitlabtest.Revoked}, private)
	_, err := f.svc.Resolve(t.Context(), pin(f.url(private)))
	required, ok := errors.AsType[*catalog.ErrGrantRequired](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "corp", required.Host)
	assert.Equal(t, "https://skill-manager.example/connect/corp", required.ConnectURL)
}

// A source on a host that is not configured keeps its own error, and asks
// nobody.
func TestSourceOfAnUnconfiguredHostSaysSo(t *testing.T) {
	svc := catalog.New(skills.New(skills.Config{Repositories: []skills.Source{{URL: "https://gitlab.example.com/a/b"}}}, nil), skills.NewResolver("http://github.invalid", nil, nil, nil))
	listing, err := svc.List(t.Context(), "", false)
	require.NoError(t, err)
	require.Len(t, listing.Repositories, 1)
	assert.Contains(t, listing.Repositories[0].Error, "not a github.com repository URL")
	sources, _, err := svc.Sources(t.Context())
	require.NoError(t, err)
	require.Len(t, sources, 1)
	assert.Contains(t, sources[0].Error, "not a github.com repository URL")
}
