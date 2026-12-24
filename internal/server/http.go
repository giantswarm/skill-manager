// Package server assembles the single HTTP listener: health endpoints, the
// REST API and the MCP streamable-HTTP endpoint, both behind the same OAuth
// guard when configured. Without OAuth there is no authentication and no
// caller: only a server nothing but a trusted proxy can reach runs that way,
// and private repositories are then refused to everyone.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/giantswarm/mcp-oauth/handler"

	"github.com/giantswarm/mcp-toolkit/health"
	"github.com/giantswarm/mcp-toolkit/httpx"
	"github.com/giantswarm/mcp-toolkit/telemetry/tracing"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/skill-manager/internal/api"
)

// Config configures the listener.
type Config struct {
	Addr    string
	MCPPath string
	// OAuth, when set, makes the server an OAuth 2.1 resource server: the MCP
	// endpoint and the REST API require a bearer token the platform IdP
	// issued (forwarded by muster, agent-manager or the portal) or this
	// server's own, and every call carries the caller's identity. Off:
	// anonymous.
	OAuth *OAuthConfig
	// Origins names the Host values a proxy in front of the listener keeps
	// and the browser origins trusted on the MCP endpoint
	// (httpx.OriginPolicyFromEnv). Empty: same-origin browsers and clients
	// without browser headers only.
	Origins httpx.OriginPolicy
	// GitHubGrants, with OAuth, serves skill-manager's own GitHub connect
	// flow on the OAuth issuer and keeps the grants it saves.
	GitHubGrants *GitHubGrants
}

// Server is the assembled HTTP server.
type Server struct {
	http   *http.Server
	mcp    *mcpserver.StreamableHTTPServer
	oauth  *oauthRuntime
	probes *health.Health
	log    *slog.Logger
}

// New builds the server.
func New(cfg Config, rest *api.REST, mcpSrv *mcpserver.MCPServer, log *slog.Logger) (*Server, error) {
	if log == nil {
		log = slog.Default()
	}
	if cfg.MCPPath == "" {
		cfg.MCPPath = "/mcp"
	}
	mux := http.NewServeMux()
	probes := health.New()
	probes.Mount(mux)

	s := &Server{probes: probes, log: log}
	if cfg.OAuth != nil {
		o, err := newOAuth(*cfg.OAuth, cfg.MCPPath, log)
		if err != nil {
			return nil, err
		}
		o.register(mux)
		s.oauth = o
		if cfg.GitHubGrants != nil {
			if err := cfg.GitHubGrants.bind(o, mux); err != nil {
				return nil, err
			}
		}
	} else if cfg.GitHubGrants != nil {
		return nil, errors.New("skill-manager's GitHub grants need OAuth: it is keyed by the caller's verified identity")
	}

	// The REST API on its own mux so one guard covers every route; the
	// health endpoints above and the OAuth metadata stay open. Each route is
	// also a pattern of the outer mux, which names the request's span; the
	// prefix takes the rest (404, 405).
	restMux := http.NewServeMux()
	rest.Register(restMux)
	guarded := s.guard(restMux)
	for _, p := range api.Patterns {
		mux.Handle(p, guarded)
	}
	mux.Handle(api.Prefix+"/", guarded)

	if mcpSrv != nil {
		s.mcp = mcpserver.NewStreamableHTTPServer(mcpSrv, s.mcpSessions(cfg)...)
		protected, err := httpx.ProtectOriginWith(s.guard(s.mcp), cfg.Origins)
		if err != nil {
			return nil, fmt.Errorf("MCP origin policy: %w", err)
		}
		mux.Handle(cfg.MCPPath, protected)
	}
	s.http = &http.Server{
		Addr:              cfg.Addr,
		Handler:           tracing.HTTPHandler(mux, "skill-manager"),
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: MCP streams outlive any fixed value.
		IdleTimeout: 120 * time.Second,
	}
	// Keep the API reachable to report upstream errors.
	probes.SetReady(true)
	return s, nil
}

// mcpSessions is how the MCP endpoint keeps sessions. A 2026-07-28 request
// always stands alone. Without skill-manager's GitHub grants a 2025-11-25
// session is stateless too, so any replica answers it. With them, a
// 2025-11-25 session keeps the capabilities its initialize declared, among
// them URL mode elicitation, which the connect URL needs; the session is
// bound to its caller and lives on the replica that holds the grants.
func (s *Server) mcpSessions(cfg Config) []mcpserver.StreamableHTTPOption {
	options := []mcpserver.StreamableHTTPOption{
		mcpserver.WithEndpointPath(cfg.MCPPath),
		mcpserver.WithAllowedHosts(cfg.Origins.AllowedHosts...),
	}
	if cfg.GitHubGrants == nil {
		return append(options, mcpserver.WithStateLess(true))
	}
	return append(options, urlelicitationmcpgo.CallerBoundLegacySessionOptions(handler.AuthorizationContextID, time.Hour)...)
}

// guard requires an authenticated caller when OAuth is on.
func (s *Server) guard(next http.Handler) http.Handler {
	if s.oauth == nil {
		return next
	}
	return s.oauth.protect(next)
}

// Handler exposes the mux (tests).
func (s *Server) Handler() http.Handler { return s.http.Handler }

// Run serves until ctx is done, then shuts down gracefully.
func (s *Server) Run(ctx context.Context) error {
	if s.oauth != nil {
		defer func() {
			oauthCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			s.oauth.shutdown(oauthCtx)
		}()
	}
	s.log.Info("listening", "addr", s.http.Addr)
	base := func() context.Context { return context.WithoutCancel(ctx) }
	if err := httpx.RunWithShutdown(ctx, s.http, 15*time.Second, base, s.drain); err != nil {
		return fmt.Errorf("http server: %w", err)
	}
	s.log.Info("server stopped")
	return nil
}

// drain takes the server out of rotation, ends the open MCP streams, which
// would keep the listener from draining, and waits for the requests in flight.
func (s *Server) drain(ctx context.Context) error {
	s.probes.SetReady(false)
	if s.mcp != nil {
		if err := s.mcp.Shutdown(ctx); err != nil {
			s.log.Warn("closing MCP sessions", "error", err)
		}
	}
	return s.http.Shutdown(ctx)
}
