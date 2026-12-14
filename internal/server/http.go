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
	"strings"
	"time"

	"github.com/giantswarm/mcp-toolkit/httpx"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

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
	http  *http.Server
	mcp   *mcpserver.StreamableHTTPServer
	oauth *oauthRuntime
	log   *slog.Logger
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
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	// Readiness does not track GitHub: the API must stay reachable so
	// clients read a failure from the response (a 502, a source's error)
	// instead of an unready Service.
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	s := &Server{log: log}
	if cfg.OAuth != nil {
		o, err := newOAuth(*cfg.OAuth, cfg.MCPPath, log)
		if err != nil {
			return nil, err
		}
		o.register(mux)
		s.oauth = o
		if cfg.GitHubGrants != nil {
			if err := cfg.GitHubGrants.bind(o, cfg.OAuth.Settings.Server.Issuer, mux); err != nil {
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
		protected, err := httpx.ProtectOriginWith(s.guardMCP(s.mcp), cfg.Origins)
		if err != nil {
			return nil, fmt.Errorf("MCP origin policy: %w", err)
		}
		// mcp-go reads a POST body whole before validating it
		// (CVE-2026-108859); the bound keeps that read to what the REST API
		// accepts.
		mux.Handle(cfg.MCPPath, http.MaxBytesHandler(protected, maxMCPBodyBytes))
	}
	s.http = &http.Server{
		Addr:              cfg.Addr,
		Handler:           traced(mux),
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: MCP streams outlive any fixed value.
		IdleTimeout: 120 * time.Second,
	}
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
	return append(options,
		mcpserver.WithStateful(true),
		mcpserver.WithSessionOwner(s.oauth.sessionOwner),
		mcpserver.WithSessionIdleTTL(mcpSessionIdleTTL))
}

// mcpSessionIdleTTL is how long a 2025-11-25 session no request used is kept.
const mcpSessionIdleTTL = time.Hour

// traced opens a server span per request, joined to an inbound traceparent,
// named after the matched route so the name stays low-cardinality. Probes
// are not traced.
func traced(mux *http.ServeMux) http.Handler {
	return otelhttp.NewHandler(mux, "skill-manager",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/healthz" && r.URL.Path != "/readyz"
		}),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			switch {
			case r.Pattern == "":
				return r.Method
			case strings.Contains(r.Pattern, " "):
				return r.Pattern
			default:
				return r.Method + " " + r.Pattern
			}
		}),
	)
}

// guard requires an authenticated caller on the REST API when OAuth is on.
func (s *Server) guard(next http.Handler) http.Handler {
	if s.oauth == nil {
		return next
	}
	return s.oauth.protectREST(next)
}

// maxMCPBodyBytes bounds an MCP request body, as the REST API bounds its own.
const maxMCPBodyBytes = 1 << 20

// guardMCP is guard for the MCP endpoint: the IdP ID token as the bearer.
func (s *Server) guardMCP(next http.Handler) http.Handler {
	if s.oauth == nil {
		return next
	}
	return s.oauth.protect(next)
}

// Handler exposes the mux (tests).
func (s *Server) Handler() http.Handler { return s.http.Handler }

// Run serves until ctx is done, then shuts down gracefully.
func (s *Server) Run(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		s.log.Info("listening", "addr", s.http.Addr)
		if err := s.http.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()
	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// The MCP streams first: an open listening stream never goes idle, and
	// Shutdown would wait for it to the deadline.
	if s.mcp != nil {
		if err := s.mcp.Shutdown(shutdownCtx); err != nil {
			s.log.Warn("closing MCP sessions", "error", err)
		}
	}
	// Then the listener: requests in flight finish with the OAuth store
	// they validate against still open.
	err := s.http.Shutdown(shutdownCtx)
	if s.oauth != nil {
		oauthCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.oauth.shutdown(oauthCtx)
	}
	if err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	s.log.Info("server stopped")
	return nil
}
