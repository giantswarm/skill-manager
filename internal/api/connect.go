package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/providers"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/skills"
)

// URLElicitor asks a tool's user to open skill-manager's connect URL of a Git
// host.
type URLElicitor = urlelicitationmcpgo.Elicitor[*providers.UserInfo]

// connectInputKey is the key a host's connect URL is asked for and answered
// under.
func connectInputKey(host skills.Host) string { return host.Name + "-connect" }

// connect answers a call that misses the user's grant at host with a URL
// elicitation of its connect URL. A grant missing at another host is that
// host's middleware's.
func connect(elicitor *URLElicitor, host skills.Host) mcpserver.ToolHandlerMiddleware {
	key := connectInputKey(host)
	message := fmt.Sprintf("Connect %s to let skill-manager read the private skill repository as you.", host.DisplayName)
	middleware := urlelicitationmcpgo.URLElicitationRequiredMiddleware(elicitor, key, handler.UserInfoFromContext,
		func(err error) (string, string, bool) {
			required, ok := errors.AsType[*catalog.ErrGrantRequired](err)
			if !ok || required.Host != host.Name {
				return "", "", false
			}
			return message, required.ConnectURL, true
		})
	return func(next mcpserver.ToolHandlerFunc) mcpserver.ToolHandlerFunc {
		return middleware(func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if answer, ok := urlelicitationmcpgo.ElicitationResultFromContext(ctx); ok && answer.Key == key {
				ctx = catalog.ContextWithConnectAccepted(ctx, host.Name)
			}
			return next(ctx, request)
		})
	}
}

func skillToolFailure(ctx context.Context, elicitor *URLElicitor, err error) (*mcp.CallToolResult, error) {
	required, ok := errors.AsType[*catalog.ErrGrantRequired](err)
	if !ok || required.ConnectURL == "" {
		return toolError(err), nil
	}
	user, ok := handler.UserInfoFromContext(ctx)
	if elicitor == nil || !ok || user == nil {
		return mcp.NewToolResultError(required.Reason), nil
	}
	return nil, err
}
