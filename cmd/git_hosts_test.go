package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/gitlabtest"
	"github.com/giantswarm/skill-manager/internal/skills"
)

func TestServeGitHostsFlag(t *testing.T) {
	hosts, err := parseGitHosts(parse(t).gitHosts)
	require.NoError(t, err)
	assert.Empty(t, hosts, "github.com alone")

	hosts, err = parseGitHosts(parse(t, `--git-hosts=[{"name":"corp","type":"gitlab","url":"https://gitlab.example.com:8443","gitlab":{"oauth":{"client":{"id":"app","secretFile":"/secret"}}}},{"name":"com","type":"gitlab","url":"https://gitlab.com"}]`).gitHosts)
	require.NoError(t, err)
	require.Len(t, hosts, 2)
	assert.Equal(t, "https://gitlab.example.com:8443", hosts[0].gitlab.URL())
	assert.Equal(t, &oauthClientConfig{ID: "app", SecretFile: "/secret"}, hosts[0].oauthClient)
	assert.Nil(t, hosts[1].oauthClient, "public projects only")

	t.Setenv("SKILL_MANAGER_GIT_HOSTS", `[{"name":"com","type":"gitlab","url":"https://gitlab.com"}]`)
	hosts, err = parseGitHosts(parse(t).gitHosts)
	require.NoError(t, err)
	assert.Len(t, hosts, 1, "the environment is the default")
}

func TestServeGitHostsFlagRefusals(t *testing.T) {
	notACA := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(notACA, []byte("no certificate"), 0o600))
	for name, value := range map[string]string{
		"no JSON":              `corp`,
		"trailing JSON":        `[] []`,
		"unknown field":        `[{"name":"corp","type":"gitlab","url":"https://gitlab.example.com","token":"x"}]`,
		"unknown type":         `[{"name":"corp","type":"gitea","url":"https://gitlab.example.com"}]`,
		"no type":              `[{"name":"corp","url":"https://gitlab.example.com"}]`,
		"http":                 `[{"name":"corp","type":"gitlab","url":"http://gitlab.example.com"}]`,
		"GitHub's name":        `[{"name":"github","type":"gitlab","url":"https://gitlab.example.com"}]`,
		"client without file":  `[{"name":"corp","type":"gitlab","url":"https://gitlab.example.com","gitlab":{"oauth":{"client":{"id":"app"}}}}]`,
		"client without id":    `[{"name":"corp","type":"gitlab","url":"https://gitlab.example.com","gitlab":{"oauth":{"client":{"secretFile":"/secret"}}}}]`,
		"same name":            `[{"name":"corp","type":"gitlab","url":"https://a.example.com"},{"name":"corp","type":"gitlab","url":"https://b.example.com"}]`,
		"same URL":             `[{"name":"a","type":"gitlab","url":"https://gitlab.example.com"},{"name":"b","type":"gitlab","url":"https://GITLAB.example.com/"}]`,
		"one below another":    `[{"name":"a","type":"gitlab","url":"https://gitlab.example.com"},{"name":"b","type":"gitlab","url":"https://gitlab.example.com/gitlab"}]`,
		"missing CA":           `[{"name":"corp","type":"gitlab","url":"https://gitlab.example.com","caFile":"/does/not/exist"}]`,
		"CA is no certificate": `[{"name":"corp","type":"gitlab","url":"https://gitlab.example.com","caFile":"` + notACA + `"}]`,
	} {
		_, err := parseGitHosts(value)
		require.ErrorContains(t, err, "--git-hosts", name)
	}
}

// caFile is trusted beside the system's authorities; without it a private
// certificate is refused.
func TestServeGitHostTrustsItsCA(t *testing.T) {
	const commit = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	server := gitlabtest.New(t, map[string]*gitlabtest.Project{"group/skills": {Visibility: gitlabtest.Public,
		Refs: map[string]string{"main": commit}, Commits: map[string]map[string]string{commit: {"x/SKILL.md": ""}}}})
	head := func(ca string) (string, error) {
		hosts, err := parseGitHosts(`[{"name":"corp","type":"gitlab","url":"` + server.URL() + `"` + ca + `}]`)
		require.NoError(t, err)
		resolver := skills.NewResolver("http://github.invalid", nil, nil, nil).WithGitLab([]*skills.GitLab{hosts[0].gitlab})
		return resolver.GitHead(t.Context(), server.URL()+"/group/skills", "")
	}
	got, err := head(`,"caFile":"` + server.CAFile(t) + `"`)
	require.NoError(t, err)
	assert.Equal(t, commit, got)
	_, err = head("")
	require.ErrorIs(t, err, skills.ErrUpstream)
}
