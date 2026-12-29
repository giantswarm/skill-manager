package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/giantswarm/mcp-oauth/oauthconfig"
	"github.com/giantswarm/mcp-toolkit/httpx"
	"github.com/giantswarm/mcp-toolkit/telemetry/metrics"
	"github.com/giantswarm/mcp-toolkit/telemetry/tracing"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/giantswarm/skill-manager/internal/api"
	"github.com/giantswarm/skill-manager/internal/catalog"
	"github.com/giantswarm/skill-manager/internal/oci"
	"github.com/giantswarm/skill-manager/internal/server"
	"github.com/giantswarm/skill-manager/internal/skills"
	"github.com/giantswarm/skill-manager/internal/tags"
)

type serveOptions struct {
	listen  string
	mcpPath string

	sources      string
	gitHosts     string
	cacheTTL     time.Duration
	githubAPIURL string
	githubToken  string
	appID        string
	appInstall   string
	appKeyFile   string

	oauthClientID         string
	oauthClientSecretFile string
	grantWait             time.Duration

	githubExchangeEndpoint   string
	githubExchangeClient     string
	githubExchangeClientFile string
	githubExchangeSecretFile string
	githubExchangeAudience   string
	githubExchangeCAFile     string
	ociRegistries            string

	oauthEnabled                  bool
	oauthBaseURL                  string
	dexIssuerURL                  string
	dexClientID                   string
	dexClientSecret               string
	dexCAFile                     string
	dexAllowPrivateIP             bool
	oauthTrustedAudiences         string
	ssoAllowPrivateIPs            bool
	ssoAllowPrivateIPJWKSHosts    string
	allowPublicClientRegistration bool

	// envErrs are the environment values that did not parse, by the flag
	// they default.
	envErrs map[string]error
	flags   *pflag.FlagSet
}

// envErr fails the start on an environment value that did not parse,
// unless its flag is given: flags win over the environment.
func (o *serveOptions) envErr() error {
	var errs []error
	for flag, err := range o.envErrs {
		if o.flags == nil || !o.flags.Changed(flag) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func newServeCmd() *cobra.Command {
	cmd, _ := newServe()
	return cmd
}

// newServe is the serve command and the options its flags fill.
func newServe() (*cobra.Command, *serveOptions) {
	o := &serveOptions{envErrs: map[string]error{}}
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the MCP server and the REST API",
		Long: `Run the skill-manager server. Every flag can also be set through the
environment variable named next to it; flags win over the environment.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServe(cmd.Context(), o)
		},
	}
	f := cmd.Flags()
	o.flags = f
	f.StringVar(&o.listen, "listen", envOr("SKILL_MANAGER_LISTEN", ":8080"), "Listen address (SKILL_MANAGER_LISTEN)")
	f.StringVar(&o.mcpPath, "mcp-path", envOr("SKILL_MANAGER_MCP_PATH", "/mcp"), "MCP endpoint path (SKILL_MANAGER_MCP_PATH)")
	f.StringVar(&o.sources, "sources", envOr("SKILL_MANAGER_SOURCES", ""), "The skill sources: a JSON array of repository URLs on github.com or a host of --git-hosts and {url, ref, path, readOnly} objects, or comma-separated URLs; ref (branch, tag or commit; empty: the default branch) is what discovery reads and a skill without a ref pins, path the directory scanned, readOnly is reported (SKILL_MANAGER_SOURCES)")
	f.StringVar(&o.gitHosts, "git-hosts", envOr("SKILL_MANAGER_GIT_HOSTS", ""), "The Git hosts skill sources may live on besides github.com, a JSON array of {name, type: gitlab, url, caFile, gitlab: {oauth: {client: {id, secretFile}}}}. url is the web URL with its port and base path; caFile adds a CA bundle. Projects everyone can read are read without a credential; with the OAuth client, every other one is read with each user's own grant (read_api), asked for at <OAuth issuer>/connect/<name>; register <OAuth issuer>/connect/<name>/callback as the application's redirect URI. Needs what --github-oauth-client-id needs. Give a host a new name when its url changes to another instance (SKILL_MANAGER_GIT_HOSTS)")
	f.DurationVar(&o.cacheTTL, "cache-ttl", envDuration(o.envErrs, "cache-ttl", "SKILL_MANAGER_CACHE_TTL", 5*time.Minute), "How long a source's discovered skills are reused (SKILL_MANAGER_CACHE_TTL)")
	f.StringVar(&o.githubAPIURL, "github-api-url", envOr("SKILL_MANAGER_GITHUB_API_URL", server.DefaultGitHubAPIURL), "GitHub REST API base URL: discovery, pinning and the user's access to a private repository (SKILL_MANAGER_GITHUB_API_URL)")
	f.StringVar(&o.githubToken, "github-token", envOr("GITHUB_TOKEN", ""), "Deprecated: prefer the GitHub App. Static GitHub token skills are read with; prefer the environment (GITHUB_TOKEN). Mutually exclusive with the GitHub App")
	f.StringVar(&o.appID, "github-app-id", envOr("SKILL_MANAGER_GITHUB_APP_ID", ""), "ID of the read-only GitHub App skills are read with: installation tokens at the App's rate limit (SKILL_MANAGER_GITHUB_APP_ID)")
	f.StringVar(&o.appInstall, "github-app-installation-id", envOr("SKILL_MANAGER_GITHUB_APP_INSTALLATION_ID", ""), "Installation ID of that App (SKILL_MANAGER_GITHUB_APP_INSTALLATION_ID)")
	f.StringVar(&o.appKeyFile, "github-app-private-key-file", envOr("SKILL_MANAGER_GITHUB_APP_PRIVATE_KEY_FILE", ""), "PEM private key file of that App (SKILL_MANAGER_GITHUB_APP_PRIVATE_KEY_FILE)")
	f.StringVar(&o.oauthClientID, "github-oauth-client-id", envOr("SKILL_MANAGER_GITHUB_OAUTH_CLIENT_ID", ""), "Client ID of skill-manager's GitHub App, of which skill-manager is the OAuth client: it keeps each user's grant and, when a private repository needs one that is missing, asks the user to connect GitHub at its connect URL (<OAuth issuer>/connect/github; register <OAuth issuer>/connect/github/callback as the App's callback URL); GitHub then decides, as the user, whether they can read it. Grants are kept in memory: one replica. Needs --enable-oauth, the authorization server and OAUTH_ENCRYPTION_KEY (SKILL_MANAGER_GITHUB_OAUTH_CLIENT_ID)")
	f.StringVar(&o.oauthClientSecretFile, "github-oauth-client-secret-file", envOr("SKILL_MANAGER_GITHUB_OAUTH_CLIENT_SECRET_FILE", ""), "Mounted client secret file of that App (SKILL_MANAGER_GITHUB_OAUTH_CLIENT_SECRET_FILE)")
	f.DurationVar(&o.grantWait, "github-grant-wait", envDuration(o.envErrs, "github-grant-wait", "SKILL_MANAGER_GITHUB_GRANT_WAIT", server.DefaultGrantWait), "How long a call retried after the user accepted the connect URL waits for their grant before asking again; keep it below the caller's timeout (muster's MCPServer spec.timeout). 0 or less: no wait (SKILL_MANAGER_GITHUB_GRANT_WAIT)")
	f.StringVar(&o.githubExchangeEndpoint, "github-token-exchange-endpoint", envOr("SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_ENDPOINT", ""), "RFC 8693 token endpoint (muster's broker) that releases the user's access token of skill-manager's GitHub App when a private repository needs it; GitHub then decides, as the user, whether they can read it. Needs --enable-oauth (SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_ENDPOINT)")
	f.StringVar(&o.githubExchangeClient, "github-token-exchange-client-id", envOr("SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_CLIENT_ID", ""), "Confidential token exchange client ID; empty reads --github-token-exchange-client-id-file (SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_CLIENT_ID)")
	f.StringVar(&o.githubExchangeClientFile, "github-token-exchange-client-id-file", envOr("SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_CLIENT_ID_FILE", ""), "Mounted confidential client ID file, read at startup when --github-token-exchange-client-id is empty (SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_CLIENT_ID_FILE)")
	f.StringVar(&o.githubExchangeSecretFile, "github-token-exchange-client-secret-file", envOr("SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_CLIENT_SECRET_FILE", ""), "Mounted confidential client secret file (SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_CLIENT_SECRET_FILE)")
	f.StringVar(&o.githubExchangeAudience, "github-token-exchange-audience", envOr("SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_AUDIENCE", ""), "RFC 8693 audience that releases the user's grant, also the App named in grant_required answers and listings (SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_AUDIENCE)")
	f.StringVar(&o.githubExchangeCAFile, "github-token-exchange-ca-file", envOr("SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_CA_FILE", ""), "Additional CA bundle for token exchange (SKILL_MANAGER_GITHUB_TOKEN_EXCHANGE_CA_FILE)")
	f.StringVar(&o.ociRegistries, "oci-registries", envOr("SKILL_MANAGER_OCI_REGISTRIES", strings.Join(oci.DefaultHosts, ",")), "Comma-separated OCI registry hosts (host or host:port) an OCI skill or plugin may come from; no other registry, and none by IP address, is asked. Empty: none (SKILL_MANAGER_OCI_REGISTRIES)")
	f.BoolVar(&o.oauthEnabled, "enable-oauth", envBool(o.envErrs, "enable-oauth", "SKILL_MANAGER_OAUTH_ENABLED", false), "Require an OAuth 2.1 bearer token on the MCP endpoint and the REST API (mcp-oauth, configured by the OAUTH_* variables) (SKILL_MANAGER_OAUTH_ENABLED)")
	f.StringVar(&o.oauthBaseURL, "oauth-base-url", envOr("SKILL_MANAGER_OAUTH_BASE_URL", ""), "Deprecated: set OAUTH_ISSUER. Public base URL of this server (SKILL_MANAGER_OAUTH_BASE_URL)")
	f.StringVar(&o.dexIssuerURL, "dex-issuer-url", envOr("DEX_ISSUER_URL", ""), "Deprecated: set OAUTH_DEX_ISSUER_URL. Dex issuer URL (DEX_ISSUER_URL)")
	f.StringVar(&o.dexClientID, "dex-client-id", envOr("DEX_CLIENT_ID", ""), "Deprecated: set OAUTH_DEX_CLIENT_ID. Dex client ID (DEX_CLIENT_ID)")
	f.StringVar(&o.dexClientSecret, "dex-client-secret", envOr("DEX_CLIENT_SECRET", ""), "Deprecated: set OAUTH_DEX_CLIENT_SECRET_FILE. Dex client secret (DEX_CLIENT_SECRET)")
	f.StringVar(&o.dexCAFile, "dex-ca-file", envOr("DEX_CA_FILE", ""), "Deprecated: set OAUTH_DEX_CA_FILE. PEM CA bundle of a Dex with a private certificate (DEX_CA_FILE)")
	f.BoolVar(&o.dexAllowPrivateIP, "allow-private-oauth-urls", envBool(o.envErrs, "allow-private-oauth-urls", "SKILL_MANAGER_OAUTH_ALLOW_PRIVATE_URLS", false), "Deprecated, no effect: the Dex client reaches private addresses and follows HTTP_PROXY, HTTPS_PROXY and NO_PROXY without it (SKILL_MANAGER_OAUTH_ALLOW_PRIVATE_URLS)")
	f.StringVar(&o.oauthTrustedAudiences, "oauth-trusted-audiences", envOr("OAUTH_TRUSTED_AUDIENCES", ""), "Deprecated: list the provider in OAUTH_TRUSTED_ISSUERS. Comma-separated OAuth client IDs whose ID tokens are accepted as bearer tokens (OAUTH_TRUSTED_AUDIENCES)")
	f.BoolVar(&o.ssoAllowPrivateIPs, "sso-allow-private-ips", envBool(o.envErrs, "sso-allow-private-ips", "SSO_ALLOW_PRIVATE_IPS", false), "Deprecated, no effect: the issuer host of the configured provider may resolve to a private address for its JWKS without it; list any other JWKS host in --sso-allow-private-ip-jwks-hosts (SSO_ALLOW_PRIVATE_IPS)")
	f.StringVar(&o.ssoAllowPrivateIPJWKSHosts, "sso-allow-private-ip-jwks-hosts", envOr("SSO_ALLOW_PRIVATE_IP_JWKS_HOSTS", ""), "Deprecated: set OAUTH_ALLOW_PRIVATE_IP_JWKS_HOSTS. Comma-separated JWKS hosts, other than the issuer's own, that may resolve to an RFC 1918 or RFC 4193 address (SSO_ALLOW_PRIVATE_IP_JWKS_HOSTS)")
	f.BoolVar(&o.allowPublicClientRegistration, "allow-public-client-registration", envBool(o.envErrs, "allow-public-client-registration", "SKILL_MANAGER_OAUTH_ALLOW_PUBLIC_REGISTRATION", false), "Deprecated: set OAUTH_ALLOW_PUBLIC_CLIENT_REGISTRATION. Accept unauthenticated dynamic client registration; labs only (SKILL_MANAGER_OAUTH_ALLOW_PUBLIC_REGISTRATION)")
	return cmd, o
}

// parseSources reads --sources.
func (o *serveOptions) parseSources() ([]skills.Source, error) {
	list, err := skills.ParseSources(o.sources)
	if err != nil {
		return nil, fmt.Errorf("--sources: %w", err)
	}
	return list, nil
}

// tokenSource is what skills are read with: the GitHub App's installation
// tokens, a static token, or nothing (anonymous).
func (o *serveOptions) tokenSource() (skills.TokenSource, error) {
	if o.appID == "" && o.appInstall == "" && o.appKeyFile == "" {
		return skills.StaticToken(o.githubToken), nil
	}
	if o.githubToken != "" {
		return nil, errors.New("--github-app-id and --github-token (GITHUB_TOKEN) are mutually exclusive: skills are read with one credential")
	}
	key, err := os.ReadFile(o.appKeyFile)
	if err != nil {
		return nil, fmt.Errorf("--github-app-private-key-file: %w", err)
	}
	return skills.NewApp(o.githubAPIURL, o.appID, o.appInstall, key, nil)
}

// serverConfig is the listener's configuration. With --enable-oauth it reads
// mcp-oauth's settings from the OAUTH_* variables, after setting those the
// deprecated options supply.
func (o *serveOptions) serverConfig(log *slog.Logger) (server.Config, error) {
	cfg := server.Config{Addr: o.listen, MCPPath: o.mcpPath, Origins: httpx.OriginPolicyFromEnv()}
	if err := validateGitHubExchange(o); err != nil {
		return server.Config{}, err
	}
	if err := validateGitHubOAuthClient(o); err != nil {
		return server.Config{}, err
	}
	if !o.oauthEnabled {
		return cfg, nil
	}
	settings, err := loadOAuthSettings(o, log)
	if err != nil {
		return server.Config{}, err
	}
	cfg.OAuth = &server.OAuthConfig{Settings: settings}
	return cfg, nil
}

func warnDeprecatedOAuthOptions(o *serveOptions, log *slog.Logger) {
	if o.dexAllowPrivateIP {
		log.Warn("--allow-private-oauth-urls (SKILL_MANAGER_OAUTH_ALLOW_PRIVATE_URLS) has no effect and will be removed: the Dex client reaches private addresses and follows HTTP_PROXY, HTTPS_PROXY and NO_PROXY without it")
	}
	if o.ssoAllowPrivateIPs {
		log.Warn("--sso-allow-private-ips (SSO_ALLOW_PRIVATE_IPS) has no effect and will be removed: the issuer host of the configured provider may resolve to a private address for its JWKS without it; list any other JWKS host in --sso-allow-private-ip-jwks-hosts")
	}
}

func runServe(ctx context.Context, o *serveOptions) error {
	log := slog.Default()
	warnDeprecatedOAuthOptions(o, log)

	// A configuration error fails the start, before anything else is built.
	if err := o.envErr(); err != nil {
		return err
	}
	sources, err := o.parseSources()
	if err != nil {
		return err
	}
	tokens, err := o.tokenSource()
	if err != nil {
		return err
	}
	gitHosts, err := parseGitHosts(o.gitHosts)
	if err != nil {
		return err
	}
	srvCfg, err := o.serverConfig(log)
	if err != nil {
		return err
	}

	// Exports only when OTEL_EXPORTER_OTLP_ENDPOINT (or OTEL_TRACES_EXPORTER)
	// is set; the W3C propagator is installed either way.
	shutdownTracing, err := tracing.Init(ctx, tracing.WithServiceName("skill-manager"), tracing.WithServiceVersion(build.Version))
	if err != nil {
		return fmt.Errorf("tracing: %w", err)
	}
	defer flush(ctx, "traces", shutdownTracing, log)
	// Serves Prometheus metrics on its own listener with
	// OTEL_METRICS_EXPORTER=prometheus (the chart's default).
	shutdownMetrics, err := metrics.Init(ctx, metrics.WithServiceName("skill-manager"), metrics.WithServiceVersion(build.Version))
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	defer flush(ctx, "metrics", shutdownMetrics, log)

	gitlabs := make([]*skills.GitLab, len(gitHosts))
	for i, host := range gitHosts {
		gitlabs[i] = host.gitlab
	}
	discoverer := skills.New(skills.Config{Repositories: sources, GitLab: gitlabs, APIURL: o.githubAPIURL, Tokens: tokens, CacheTTL: o.cacheTTL, Tags: tags.AgentChartRule()}, log)
	// An empty list is no registry, not the defaults.
	registries := append([]string{}, splitList(o.ociRegistries)...)
	resolver := skills.NewResolver(o.githubAPIURL, tokens, nil, oci.NewRegistry(registries, nil)).WithGitLab(gitlabs)
	svc := catalog.New(discoverer, resolver)
	var musterGrant *catalog.Grant
	if o.githubExchangeEndpoint != "" {
		exchange := o.gitHubExchangeConfig()
		exchange.Logger = log
		grant, err := server.NewGitHubExchange(exchange)
		if err != nil {
			return err
		}
		musterGrant = &grant
		svc.WithGitHubGrant(grant)
	}
	// 0 or less is no wait, which the grants take as a negative one.
	wait := o.grantWait
	if wait <= 0 {
		wait = -1
	}
	if o.oauthClientID != "" {
		app := "github"
		if musterGrant != nil {
			app = musterGrant.App
		}
		// skill-manager's own grant first, then muster's, so nobody signs in
		// again on upgrade.
		grants, err := server.NewGitHubGrants(server.GitHubGrantsConfig{ClientID: o.oauthClientID, ClientSecretFile: o.oauthClientSecretFile, App: app, Fallback: musterGrant, Wait: wait, Logger: log})
		if err != nil {
			return err
		}
		srvCfg.Grants = append(srvCfg.Grants, grants)
		svc.WithGitHubGrant(grants.Grant())
	}
	for _, host := range gitHosts {
		if host.oauthClient == nil {
			continue
		}
		if srvCfg.OAuth == nil {
			return fmt.Errorf("--git-hosts: the OAuth client of %s requires --enable-oauth", host.gitlab.Host().Name)
		}
		grants, err := server.NewGitLabGrants(server.GitLabGrantsConfig{Host: host.gitlab, ClientID: host.oauthClient.ID, ClientSecretFile: host.oauthClient.SecretFile, HTTPClient: host.client, Wait: wait, Logger: log})
		if err != nil {
			return err
		}
		srvCfg.Grants = append(srvCfg.Grants, grants)
		svc.WithGrant(grants.Host(), grants.Grant())
	}
	elicitor, err := urlElicitor(log)
	if err != nil {
		return err
	}
	if len(srvCfg.Grants) > 0 && elicitor == nil {
		return errors.New("--github-oauth-client-id and an OAuth client in --git-hosts need OAUTH_ENCRYPTION_KEY (or OAUTH_ENCRYPTION_KEY_FILE): the connect URL is offered as a URL elicitation whose requestState it seals")
	}
	for _, warning := range o.deprecations() {
		log.Warn(warning)
	}
	log.Info("skill sources configured", "sources", len(sources), "githubApp", o.appID != "", "githubTokenExchange", o.githubExchangeEndpoint != "", "githubOAuthClient", o.oauthClientID != "", "gitHosts", len(gitHosts))

	srv, err := server.New(srvCfg, api.NewREST(svc, log), api.NewMCPServer(svc, build.Version, elicitor), log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	return srv.Run(ctx)
}

// flush runs an exporter's shutdown with a bounded timeout, after the server
// stopped.
func flush(ctx context.Context, what string, shutdown func(context.Context) error, log *slog.Logger) {
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := shutdown(shutdownCtx); err != nil {
		log.Warn("flushing "+what+" failed", "error", err)
	}
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

// envBool is key's boolean, def when unset; a value that does not parse is
// recorded in errs under flag and fails the start unless flag is given.
func envBool(errs map[string]error, flag, key string, def bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		errs[flag] = fmt.Errorf("%s=%q is not a boolean", key, v)
		return def
	}
	return b
}

// envDuration is key's Go duration, def when unset; a value that does not
// parse is recorded in errs under flag and fails the start unless flag is
// given.
func envDuration(errs map[string]error, flag, key string, def time.Duration) time.Duration {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		errs[flag] = fmt.Errorf("%s=%q is not a Go duration", key, v)
		return def
	}
	return d
}

func (o *serveOptions) gitHubExchangeConfig() server.GitHubExchangeConfig {
	return server.GitHubExchangeConfig{TokenEndpoint: o.githubExchangeEndpoint, ClientID: o.githubExchangeClient, ClientIDFile: o.githubExchangeClientFile, ClientSecretFile: o.githubExchangeSecretFile, Audience: o.githubExchangeAudience, CAFile: o.githubExchangeCAFile}
}

// urlElicitor asks a tool's user to open skill-manager's connect URL, with
// requestState sealed by a key mcp-oauth derives from OAUTH_ENCRYPTION_KEY;
// nil when it is not set.
func urlElicitor(log *slog.Logger) (*api.URLElicitor, error) {
	sealer, err := oauthconfig.NewRequestStateSealerFromEnv()
	if err != nil {
		return nil, fmt.Errorf("request state key: %w", err)
	}
	if sealer == nil {
		return nil, nil
	}
	return urlelicitationmcpgo.New(sealer, urlelicitationmcpgo.WithLogger(log))
}

// validateGitHubOAuthClient checks the options of skill-manager's own OAuth
// client of its GitHub App: the grants it keeps are keyed by the user's
// verified identity.
func validateGitHubOAuthClient(o *serveOptions) error {
	if o.oauthClientID == "" {
		if o.oauthClientSecretFile != "" {
			return errors.New("--github-oauth-client-secret-file requires --github-oauth-client-id")
		}
		return nil
	}
	if !o.oauthEnabled {
		return errors.New("--github-oauth-client-id requires --enable-oauth")
	}
	if o.oauthClientSecretFile == "" {
		return errors.New("--github-oauth-client-id requires --github-oauth-client-secret-file")
	}
	return nil
}

// validateGitHubExchange checks the token exchange options: they need the
// user's IdP token, which the OAuth resource server validates.
func validateGitHubExchange(o *serveOptions) error {
	if o.githubExchangeEndpoint == "" {
		if o.githubExchangeClient != "" || o.githubExchangeClientFile != "" || o.githubExchangeSecretFile != "" || o.githubExchangeAudience != "" || o.githubExchangeCAFile != "" {
			return errors.New("GitHub token exchange options require --github-token-exchange-endpoint")
		}
		return nil
	}
	if !o.oauthEnabled {
		return errors.New("GitHub token exchange requires --enable-oauth")
	}
	return o.gitHubExchangeConfig().Validate()
}

// deprecations are the warnings for deprecated options in use.
func (o *serveOptions) deprecations() []string {
	var warnings []string
	if o.githubToken != "" {
		warnings = append(warnings, "--github-token (GITHUB_TOKEN) is deprecated: read skills with the GitHub App (--github-app-id)")
	}
	return warnings
}
