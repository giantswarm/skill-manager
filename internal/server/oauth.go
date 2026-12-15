package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/oauthconfig"
	"github.com/giantswarm/mcp-oauth/providers"
	"github.com/giantswarm/mcp-oauth/providers/oidc"
	"github.com/giantswarm/mcp-oauth/security"
	oauthserver "github.com/giantswarm/mcp-oauth/server"
	"github.com/giantswarm/mcp-oauth/thirdparty"

	"github.com/giantswarm/skill-manager/internal/api"
	"github.com/giantswarm/skill-manager/internal/identity"
)

// OAuthConfig makes skill-manager an OAuth 2.1 resource server (mcp-oauth)
// in front of the MCP endpoint and the REST API. The OpenID Provider people
// sign in with is the authority: on the Agent Platform, muster forwards the
// session's ID token byte-identical (MCPServer auth.forwardToken), and
// agent-manager and the portal forward the person's ID token; it is
// validated against the provider's JWKS as a trusted issuer
// (OAUTH_TRUSTED_ISSUERS). The caller's identity then travels with the
// request (identity package).
type OAuthConfig struct {
	// Settings is mcp-oauth's configuration, read from the OAUTH_* variables
	// by mcp-oauth's oauthconfig.
	Settings oauthconfig.Settings
	// ServiceToken, when set, is a bearer the REST API admits as the
	// platform's own service caller (identity.ContextWithService): agent-
	// manager's migrate, which has no caller. Compared in constant time.
	ServiceToken string
}

type oauthRuntime struct {
	server       *oauthserver.Server
	handler      *handler.Handler
	grantStore   func() thirdparty.GrantStore
	cleanup      func(context.Context) error
	serviceToken string
	mcpPath      string
	log          *slog.Logger
}

func newOAuth(cfg OAuthConfig, mcpPath string, log *slog.Logger) (*oauthRuntime, error) {
	settings := cfg.Settings
	if settings.Server == nil {
		return nil, errors.New("oauth: no server settings")
	}
	serverConfig := *settings.Server
	serverConfig.ResourceMetadataByPath = protectedResources(&serverConfig, mcpPath)
	settings.Server = &serverConfig
	settings.Logger = log
	if settings.Dex != nil {
		dexConfig := *settings.Dex
		dexConfig.Logger = log
		settings.Dex = &dexConfig
	}
	runtime, cleanup, err := oauthconfig.Setup(settings, oauthserver.WithAuditor(security.NewAuditor(log, true)))
	if err != nil {
		return nil, fmt.Errorf("oauth: %w", err)
	}
	log.Info("OAuth resource server enabled", "issuer", serverConfig.Issuer,
		"authorizationServer", !serverConfig.DisableAuthorizationServer,
		"trustedAudiences", serverConfig.TrustedAudiences, "trustedIssuers", len(settings.TrustedIssuers))
	return &oauthRuntime{server: runtime.Server, handler: runtime.Handler, grantStore: runtime.ThirdPartyGrantStore, cleanup: cleanup,
		serviceToken: cfg.ServiceToken, mcpPath: mcpPath, log: log}, nil
}

// protectedResources adds the REST API and the MCP endpoint to the protected
// resources the configuration names. A path the configuration already
// describes keeps its entry; an added one advertises the main resource's
// authorization servers, as OAUTH_ADDITIONAL_RESOURCES entries do.
func protectedResources(configuration *oauthserver.Config, mcpPath string) map[string]oauthserver.ProtectedResourceConfig {
	resources := maps.Clone(configuration.ResourceMetadataByPath)
	if resources == nil {
		resources = map[string]oauthserver.ProtectedResourceConfig{}
	}
	// Metadata lookup ignores a trailing slash, so "/mcp/" describes "/mcp".
	described := func(path string) (oauthserver.ProtectedResourceConfig, bool) {
		for key, resource := range resources {
			if strings.TrimRight(key, "/") == strings.TrimRight(path, "/") {
				return resource, true
			}
		}
		return oauthserver.ProtectedResourceConfig{}, false
	}
	var advertised []string
	if main, err := url.Parse(configuration.GetResourceIdentifier()); err == nil {
		resource, _ := described(main.EscapedPath())
		advertised = resource.AuthorizationServers
	}
	for _, path := range []string{api.Prefix, mcpPath} {
		if path == "" || path == "/" {
			continue
		}
		if _, ok := described(path); !ok {
			resources[path] = oauthserver.ProtectedResourceConfig{AuthorizationServers: advertised}
		}
	}
	return resources
}

func (o *oauthRuntime) register(mux *http.ServeMux) {
	o.handler.RegisterOAuthRoutes(mux, handler.OAuthRoutesOptions{MCPPath: o.mcpPath, IncludeMetadata: true})
}

// protect requires a valid bearer token (mcp-oauth ValidateToken: this
// server's own access tokens, or a forwarded ID token of a trusted issuer)
// and then attaches the caller to the request.
func (o *oauthRuntime) protect(next http.Handler) http.Handler {
	return o.handler.ValidateToken(o.attachIdentity(next))
}

// sessionOwner names the caller that owns a 2025-11-25 MCP session: the
// account behind the validated bearer at its issuer, and whether an agent
// acts for it, so neither another person nor an agent acting for this one
// uses the session. A caller with no subject identifier gets a value no
// other request repeats, so its session serves no later request.
func (o *oauthRuntime) sessionOwner(r *http.Request) string {
	id, _ := identity.FromContext(r.Context())
	info, _ := handler.UserInfoFromContext(r.Context())
	subject, err := o.server.SubjectIdentifier(info)
	if id == nil || err != nil {
		return rand.Text()
	}
	return fmt.Sprintf("%q %q %t", subject.Issuer, subject.Subject, id.Delegated)
}

// protectREST is protect for the REST API: the service token is the
// platform's own caller on POST /v1/resolve, and nowhere else; any other
// request carries the person's ID token as its bearer.
func (o *oauthRuntime) protectREST(next http.Handler) http.Handler {
	plain := o.protect(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.serviceToken != "" && r.Method == http.MethodPost && r.URL.Path == "/v1/resolve" &&
			subtle.ConstantTimeCompare([]byte(bearerToken(r)), []byte(o.serviceToken)) == 1 {
			ctx := identity.ContextWith(identity.ContextWithService(r.Context()), &identity.Identity{Subject: "service", Source: identity.SourceService})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		plain.ServeHTTP(w, r)
	})
}

// attachIdentity translates the validated mcp-oauth user into the request's
// identity, with the person's ID token: a forwarded one is the bearer
// itself, one this server issued has the provider's ID token stored next to
// it. A bearer that yields no ID token is refused: every caller is a person
// the provider signed in.
func (o *oauthRuntime) attachIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		info, ok := handler.UserInfoFromContext(ctx)
		if !ok || info == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := &identity.Identity{Subject: info.ID, Email: info.Email, Name: info.Name, Groups: info.Groups, Source: identity.SourceOAuth}
		if info.TokenSource == providers.TokenSourceSSO || info.TokenSource == providers.TokenSourceTrustedIssuer {
			id.Source = identity.SourceSSO
		}
		idToken, err := handler.ProviderIDTokenFromContext(ctx)
		if err != nil || idToken == "" {
			o.refuse(w, r, id)
			return
		}
		if claims, err := oidc.ParseUnverifiedClaims(idToken); err == nil {
			if actor, exists := claims["act"]; exists && actor != nil {
				id.Delegated = true
			}
		}
		o.log.DebugContext(ctx, "authenticated request", slog.Any("user", info), "source", id.Source, "path", r.URL.Path)
		next.ServeHTTP(w, r.WithContext(identity.ContextWithToken(identity.ContextWith(ctx, id), idToken)))
	})
}

// refuse answers 401 for a caller mcp-oauth authenticated whose bearer yields
// no provider ID token.
func (o *oauthRuntime) refuse(w http.ResponseWriter, r *http.Request, id *identity.Identity) {
	const reason = "the bearer is neither an ID token of a trusted issuer nor a token this server issued"
	o.log.Warn("request refused: "+reason, "source", id.Source, "path", r.URL.Path)
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", error_description="`+reason+`"`)
	writeError(w, http.StatusUnauthorized, "unauthorized: "+reason)
}

// bearerToken is the credential of an Authorization: Bearer header, its scheme
// matched case-insensitively (RFC 9110 §11.1) as mcp-oauth matches it; "" for
// any other header.
func bearerToken(r *http.Request) string {
	scheme, token, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func (o *oauthRuntime) shutdown(ctx context.Context) {
	if err := o.cleanup(ctx); err != nil {
		o.log.Warn("oauth server shutdown", "error", err)
	}
}

// writeError is a refusal as the REST API's JSON error body.
func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
