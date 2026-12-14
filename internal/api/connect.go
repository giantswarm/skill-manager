package api

import (
	"context"
	"errors"
	"log/slog"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/providers"
	"github.com/giantswarm/mcp-toolkit/urlelicitation"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/skill-manager/internal/catalog"
)

// URLElicitor asks a tool's caller to open skill-manager's GitHub connect
// URL, with requestState sealed for the validated caller.
type URLElicitor = urlelicitationmcpgo.Elicitor[*providers.UserInfo]

// connectInputKey names the connect URL's elicitation in inputRequests.
const connectInputKey = "github-connect"

const connectMessage = "skill-manager asks you to connect GitHub, so it can read the private skill repository as you."

var connectOutcome = map[mcp.ElicitationResponseAction]string{
	mcp.ElicitationResponseActionDecline: "declined",
	mcp.ElicitationResponseActionCancel:  "cancelled",
}

// connector answers a call that needs the person's GitHub grant with the
// connect URL as a URL elicitation, and reads the answer of its retry.
type connector struct {
	elicitor *URLElicitor
	log      *slog.Logger
}

// retried reads a 2026-07-28 retry's answer to the connect elicitation: a
// declined or cancelled one ends the call, an accepted one lets the call wait
// for the grant, since accept means the person agreed to open the URL, not
// that they finished.
func (c *connector) retried(next mcpserver.ToolHandlerFunc) mcpserver.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if c.elicitor == nil || req.Params.RequestState == "" {
			return next(ctx, req)
		}
		user, ok := handler.UserInfoFromContext(ctx)
		if !ok {
			return next(ctx, req)
		}
		answer, err := c.elicitor.Result(ctx, req, user)
		if err != nil {
			return nil, err
		}
		if answer != nil && answer.Key == connectInputKey {
			if answer.Action != mcp.ElicitationResponseActionAccept {
				return mcp.NewToolResultError("Connecting GitHub was " + connectOutcome[answer.Action] + ", so the private skill repository was not read. Do not retry unless the person asks to."), nil
			}
			ctx = catalog.ContextWithConnectAccepted(ctx)
		}
		return next(ctx, req)
	}
}

// fail answers a failed call. A missing grant with a connect URL is a URL
// elicitation; the URL never goes into a tool result, which reaches the
// model.
func (c *connector) fail(ctx context.Context, req mcp.CallToolRequest, err error) (*mcp.CallToolResult, error) {
	grant, ok := errors.AsType[*catalog.ErrGrantRequired](err)
	if !ok || grant.ConnectURL == "" {
		return toolError(err), nil
	}
	user, ok := handler.UserInfoFromContext(ctx)
	if c.elicitor == nil || !ok {
		return mcp.NewToolResultError(grant.Reason), nil
	}
	res, err := c.elicitor.Elicit(ctx, req, user, urlelicitation.URLParams{Key: connectInputKey, Message: connectMessage, URL: grant.ConnectURL}, nil)
	if err != nil {
		if _, required := errors.AsType[mcp.URLElicitationRequiredError](err); required {
			return nil, err
		}
		c.log.ErrorContext(ctx, "GitHub connect URL elicitation failed", slog.Any("error", err))
		return mcp.NewToolResultError("GitHub authorization is unavailable"), nil
	}
	return res, nil
}
