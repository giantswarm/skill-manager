package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/catalog/catalogtest"
	"github.com/giantswarm/skill-manager/internal/gitlabtest"
	"github.com/giantswarm/skill-manager/internal/skills"
)

const gitLabConnectURL = "https://skill-manager.example/connect/corp?link=sealed"

// hostGrant asks to connect a host until token is set; accepted records
// whether the last call was a retry after the user agreed to that host's URL.
type hostGrant struct {
	host, connectURL, token string
	accepted                bool
}

func (g *hostGrant) grant() catalog.Grant {
	return catalog.Grant{App: g.host, Token: func(ctx context.Context) (catalog.UserAccessToken, error) {
		g.accepted = catalog.ConnectAccepted(ctx, g.host)
		if g.token == "" {
			return catalog.UserAccessToken{}, &catalog.ErrGrantRequired{App: g.host, Reason: "connect it", ConnectURL: g.connectURL}
		}
		return catalog.UserAccessToken{Value: g.token}, nil
	}}
}

// The input key and the wording of github.com are what clients saw before
// there were other hosts.
func TestGitHubKeepsItsInputKey(t *testing.T) {
	require.Equal(t, "github-connect", connectInputKey(skills.GitHub))
	answer := send(t, privateService(&connectGrant{}), newElicitor(t), privateResolve(modernMeta(true)))
	request := answer["result"].(map[string]any)["inputRequests"].(map[string]any)["github-connect"].(map[string]any)["params"].(map[string]any)
	require.Equal(t, "Connect GitHub to let skill-manager read the private skill repository as you.", request["message"])
}

// A call that needs two hosts asks for them one after the other, each under
// its own key, and pins once both are connected.
func TestEachHostAsksForItsOwnConnectURL(t *testing.T) {
	const commit = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	const project = "platform/ai/agents/skills"
	server := gitlabtest.New(t, map[string]*gitlabtest.Project{project: {Visibility: gitlabtest.Private,
		Refs: map[string]string{"main": commit}, Commits: map[string]map[string]string{commit: {"triage/SKILL.md": "---\nname: triage\n---\n"}}}})
	instance, err := skills.NewGitLab(skills.GitLabConfig{Name: "corp", URL: server.URL(), HTTPClient: server.Client()})
	require.NoError(t, err)
	instances := []*skills.GitLab{instance}
	github := &hostGrant{host: "github", connectURL: connectURL}
	gitlab := &hostGrant{host: "corp", connectURL: gitLabConnectURL}
	svc := catalog.New(skills.New(skills.Config{GitLab: instances}, nil), twoHosts{Pinner: &catalogtest.Pinner{}, gitlab: skills.NewResolver("http://github.invalid", nil, nil, nil).WithGitLab(instances)})
	svc.WithGitHubGrant(github.grant()).WithGrant(instance.Host(), gitlab.grant())
	elicitor := newElicitor(t)

	call := func(meta map[string]any) map[string]any {
		msg := privateResolve(meta)
		arguments := msg["params"].(map[string]any)["arguments"].(map[string]any)
		arguments["skills"] = append(arguments["skills"].([]any), map[string]any{"name": "triage", "path": "triage", "git": map[string]any{"url": server.URL() + "/" + project}})
		answer := send(t, svc, elicitor, msg)
		require.Nil(t, answer["error"], answer)
		return answer["result"].(map[string]any)
	}
	asked := func(result map[string]any, key string) map[string]any {
		requests := result["inputRequests"].(map[string]any)
		require.Len(t, requests, 1)
		return requests[key].(map[string]any)["params"].(map[string]any)
	}
	accept := func(result map[string]any, key string) map[string]any {
		meta := modernMeta(true)
		meta["inputResponses"] = map[string]any{key: map[string]any{"action": "accept"}}
		meta["requestState"] = result["requestState"]
		return meta
	}

	first := call(modernMeta(true))
	require.Equal(t, connectURL, asked(first, "github-connect")["url"])

	github.token = "ghu-alice"
	second := call(accept(first, "github-connect"))
	require.True(t, github.accepted)
	require.False(t, gitlab.accepted, "agreeing to connect GitHub is no agreement to connect GitLab")
	require.Equal(t, gitLabConnectURL, asked(second, "corp-connect")["url"])
	require.Contains(t, asked(second, "corp-connect")["message"], "Connect GitLab (127.0.0.1:")

	gitlab.token = gitlabtest.Alice
	done := call(accept(second, "corp-connect"))
	require.True(t, gitlab.accepted)
	require.NotEqual(t, true, done["isError"], done)
	raw, err := json.Marshal(done["structuredContent"])
	require.NoError(t, err)
	require.Contains(t, string(raw), commit)
}

// twoHosts pins github.com with the fake and GitLab with the resolver.
type twoHosts struct {
	*catalogtest.Pinner
	gitlab *skills.Resolver
}

func (p twoHosts) RequireReadable(ctx context.Context, repoURL string) error {
	if repoURL == catalogtest.PrivateRepo {
		return p.Pinner.RequireReadable(ctx, repoURL)
	}
	return p.gitlab.RequireReadable(ctx, repoURL)
}
