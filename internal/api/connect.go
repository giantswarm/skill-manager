package api

import (
	"context"
	"errors"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/providers"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/skill-manager/internal/catalog"
)

// URLElicitor asks a tool's caller to open skill-manager's GitHub connect URL.
type URLElicitor = urlelicitationmcpgo.Elicitor[*providers.UserInfo]

const connectInputKey = "github-connect"

func connectGitHub(elicitor *URLElicitor) mcpserver.ToolHandlerMiddleware {
	middleware := urlelicitationmcpgo.URLElicitationRequiredMiddleware(elicitor, connectInputKey, handler.UserInfoFromContext,
		func(err error) (string, string, bool) {
			required, ok := errors.AsType[*catalog.ErrGrantRequired](err)
			if !ok {
				return "", "", false
			}
			return "Connect GitHub to let skill-manager read the private skill repository as you.", required.ConnectURL, true
		})
	return func(next mcpserver.ToolHandlerFunc) mcpserver.ToolHandlerFunc {
		return middleware(func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if answer, ok := urlelicitationmcpgo.ElicitationResultFromContext(ctx); ok && answer.Key == connectInputKey {
				ctx = catalog.ContextWithConnectAccepted(ctx)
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
