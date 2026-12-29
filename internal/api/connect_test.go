package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/providers"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/catalog/catalogtest"
	"github.com/giantswarm/skill-manager/internal/skills"
)

const connectURL = "https://skill-manager.example/connect/github?link=sealed"

// sealer seals requestState for one user and request, in the clear.
type sealer struct{}

type sealed struct {
	User    string `json:"user"`
	Request string `json:"request"`
	Payload []byte `json:"payload"`
}

func (sealer) Seal(user *providers.UserInfo, request string, payload []byte, _ time.Duration) (string, error) {
	raw, err := json.Marshal(sealed{User: user.ID, Request: request, Payload: payload})
	return string(raw), err
}

func (sealer) Open(user *providers.UserInfo, request, state string) ([]byte, error) {
	var s sealed
	if err := json.Unmarshal([]byte(state), &s); err != nil || s.User != user.ID || s.Request != request {
		return nil, errors.New("invalid requestState")
	}
	return s.Payload, nil
}

// connectGrant asks alice to connect GitHub until saved is set; accepted
// records whether the last call was a retry after she agreed to.
type connectGrant struct {
	saved    bool
	calls    int
	accepted bool
}

func (g *connectGrant) grant() catalog.Grant {
	return catalog.Grant{App: "skills-app", Token: func(ctx context.Context) (catalog.UserAccessToken, error) {
		g.calls++
		g.accepted = catalog.ConnectAccepted(ctx, skills.GitHub.Name)
		if !g.saved {
			return catalog.UserAccessToken{}, &catalog.ErrGrantRequired{App: "skills-app", Reason: "connect GitHub", ConnectURL: connectURL}
		}
		return catalog.UserAccessToken{Value: "ghu-alice"}, nil
	}}
}

func newElicitor(t *testing.T) *URLElicitor {
	t.Helper()
	e, err := urlelicitationmcpgo.New[*providers.UserInfo](sealer{})
	require.NoError(t, err)
	return e
}

func privateResolve(meta map[string]any) map[string]any {
	params := map[string]any{"name": ToolResolveSkills, "arguments": map[string]any{
		"skills": []any{map[string]any{"name": "secret", "path": "secret", "git": map[string]any{"url": catalogtest.PrivateRepo, "ref": "main"}}},
	}}
	for k, v := range meta {
		params[k] = v
	}
	return map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": params}
}

// modernMeta is the _meta of a 2026-07-28 request; withURL declares URL
// elicitation.
func modernMeta(withURL bool) map[string]any {
	capabilities := map[string]any{}
	if withURL {
		capabilities["elicitation"] = map[string]any{"url": map[string]any{}}
	}
	return map[string]any{"_meta": map[string]any{
		mcp.MetaKeyProtocolVersion:    "2026-07-28",
		mcp.MetaKeyClientInfo:         map[string]any{"name": "t", "version": "0"},
		mcp.MetaKeyClientCapabilities: capabilities,
	}}
}

func send(t *testing.T, svc *catalog.Service, elicitor *URLElicitor, msg map[string]any) map[string]any {
	t.Helper()
	ctx := handler.ContextWithUserInfo(t.Context(), &providers.UserInfo{ID: "alice"})
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	out, err := json.Marshal(NewMCPServer(svc, "test", elicitor).HandleMessage(ctx, raw))
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(out, &parsed), string(out))
	return parsed
}

func privateService(grant *connectGrant) *catalog.Service {
	return catalog.New(catalogtest.Lister{}, &catalogtest.Pinner{}).WithGitHubGrant(grant.grant())
}

func TestMissingGrantIsAURLElicitationOfTheConnectURL(t *testing.T) {
	grant := &connectGrant{}
	svc, elicitor := privateService(grant), newElicitor(t)

	first := send(t, svc, elicitor, privateResolve(modernMeta(true)))
	require.Nil(t, first["error"], first)
	result := first["result"].(map[string]any)
	require.Equal(t, "input_required", result["resultType"])
	request := result["inputRequests"].(map[string]any)[connectInputKey(skills.GitHub)].(map[string]any)["params"].(map[string]any)
	require.Equal(t, "url", request["mode"])
	require.Equal(t, connectURL, request["url"])
	require.False(t, grant.accepted)

	retry := modernMeta(true)
	retry["inputResponses"] = map[string]any{connectInputKey(skills.GitHub): map[string]any{"action": "accept"}}
	retry["requestState"] = result["requestState"]
	grant.saved = true
	answer := send(t, svc, elicitor, privateResolve(retry))
	require.Nil(t, answer["error"], answer)
	require.NotEqual(t, "input_required", answer["result"].(map[string]any)["resultType"], answer)
	require.True(t, grant.accepted, "the accepted retry may wait for the grant")
}

func TestDeclinedConnectEndsTheCall(t *testing.T) {
	for _, action := range []string{"decline", "cancel"} {
		t.Run(action, func(t *testing.T) {
			grant := &connectGrant{}
			svc, elicitor := privateService(grant), newElicitor(t)
			first := send(t, svc, elicitor, privateResolve(modernMeta(true)))
			retry := modernMeta(true)
			retry["inputResponses"] = map[string]any{connectInputKey(skills.GitHub): map[string]any{"action": action}}
			retry["requestState"] = first["result"].(map[string]any)["requestState"]
			calls := grant.calls

			answer := send(t, svc, elicitor, privateResolve(retry))
			result := answer["result"].(map[string]any)
			require.Equal(t, true, result["isError"], answer)
			require.NotContains(t, result["content"].([]any)[0].(map[string]any)["text"], connectURL)
			require.Equal(t, calls, grant.calls, "the grant is not asked again")
		})
	}
}

func TestConnectURLNeverReachesAToolResult(t *testing.T) {
	for name, elicitor := range map[string]*URLElicitor{"no elicitor": nil, "client without URL elicitation": newElicitor(t)} {
		t.Run(name, func(t *testing.T) {
			answer := send(t, privateService(&connectGrant{}), elicitor, privateResolve(modernMeta(false)))
			raw, err := json.Marshal(answer)
			require.NoError(t, err)
			require.NotContains(t, string(raw), connectURL)
			require.Equal(t, true, answer["result"].(map[string]any)["isError"], answer)
		})
	}
}
