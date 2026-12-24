package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/oauthconfig"
	"github.com/giantswarm/mcp-oauth/security"
	oauthserver "github.com/giantswarm/mcp-oauth/server"

	"github.com/giantswarm/skill-manager/internal/api"
)

// OAuthConfig makes skill-manager an OAuth 2.1 resource server (mcp-oauth)
// in front of the MCP endpoint and the REST API. The OpenID Provider people
// sign in with is the authority: on the Agent Platform, muster forwards the
// session's ID token byte-identical (MCPServer auth.forwardToken), and
// agent-manager and the portal forward the person's ID token; it is
// validated against the provider's JWKS as a trusted issuer
// (OAUTH_TRUSTED_ISSUERS). The validated caller then travels with the request
// (handler.UserInfoFromContext, handler.ProviderIDTokenFromContext).
type OAuthConfig struct {
	// Settings is mcp-oauth's configuration, read from the OAUTH_* variables
	// by mcp-oauth's oauthconfig.
	Settings oauthconfig.Settings
}

type oauthRuntime struct {
	runtime *oauthconfig.Runtime
	handler *handler.Handler
	cleanup func(context.Context) error
	log     *slog.Logger
}

func newOAuth(cfg OAuthConfig, mcpPath string, log *slog.Logger) (*oauthRuntime, error) {
	settings := cfg.Settings
	if settings.Server == nil {
		return nil, errors.New("oauth: no server settings")
	}
	settings.Logger = log
	settings.ProtectedPaths = append(settings.ProtectedPaths, api.Prefix, mcpPath)
	runtime, cleanup, err := oauthconfig.Setup(settings, oauthserver.WithAuditor(security.NewAuditor(log, true)))
	if err != nil {
		return nil, fmt.Errorf("oauth: %w", err)
	}
	log.Info("OAuth resource server enabled", "issuer", settings.Server.Issuer,
		"authorizationServer", !settings.Server.DisableAuthorizationServer,
		"trustedAudiences", settings.Server.TrustedAudiences, "trustedIssuers", len(settings.TrustedIssuers))
	return &oauthRuntime{runtime: runtime, handler: runtime.Handler, cleanup: cleanup, log: log}, nil
}

func (o *oauthRuntime) register(mux *http.ServeMux) {
	o.handler.RegisterOAuthRoutes(mux, handler.OAuthRoutesOptions{IncludeMetadata: true})
}

// protect requires a valid bearer token (mcp-oauth ValidateToken: this
// server's own access tokens, or a forwarded ID token of a trusted issuer)
// that yields the provider's ID token: every caller is a person the provider
// signed in.
func (o *oauthRuntime) protect(next http.Handler) http.Handler {
	return o.handler.ValidateToken(o.handler.RequireProviderIDToken(next))
}

func (o *oauthRuntime) shutdown(ctx context.Context) {
	if err := o.cleanup(ctx); err != nil {
		o.log.Warn("oauth server shutdown", "error", err)
	}
}
