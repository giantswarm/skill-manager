package cmd

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/skill-manager/internal/skills"
)

// parse runs the serve command's flag parsing over args.
func parse(t *testing.T, args ...string) *serveOptions {
	t.Helper()
	cmd, o := newServe()
	require.NoError(t, cmd.Flags().Parse(args))
	return o
}

// --sources takes the chart's JSON list: URLs and {url, ref, path, readOnly}.
func TestServeSourcesFlag(t *testing.T) {
	o := parse(t, `--sources=[{"url":"https://github.com/giantswarm/agent-platform","ref":"v4.180.0","path":"skills","readOnly":true},"https://github.com/giantswarm/agent-skills"]`)
	got, err := o.parseSources()
	require.NoError(t, err)
	assert.Equal(t, []skills.Source{
		{URL: "https://github.com/giantswarm/agent-platform", Ref: "v4.180.0", Path: "skills", ReadOnly: true},
		{URL: "https://github.com/giantswarm/agent-skills"},
	}, got)

	t.Setenv("SKILL_MANAGER_SOURCES", "https://github.com/giantswarm/agent-skills")
	got, err = parse(t).parseSources()
	require.NoError(t, err)
	assert.Equal(t, []skills.Source{{URL: "https://github.com/giantswarm/agent-skills"}}, got, "the environment is the default")
}

// A configuration the sources cannot be served from fails the start, naming
// the flag.
func TestServeSourcesFlagRefusesOverlaps(t *testing.T) {
	o := parse(t, `--sources=[{"url":"https://github.com/giantswarm/x","path":"skills"},{"url":"https://github.com/giantswarm/x","path":"skills/a"}]`)
	_, err := o.parseSources()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--sources")
	assert.Contains(t, err.Error(), "overlapping")
}

// Skills are read with one credential: the GitHub App, a token, or none.
func TestServeTokenSource(t *testing.T) {
	ts, err := parse(t).tokenSource()
	require.NoError(t, err)
	assert.Equal(t, skills.StaticToken(""), ts, "anonymous")

	ts, err = parse(t, "--github-token=t0k").tokenSource()
	require.NoError(t, err)
	assert.Equal(t, skills.StaticToken("t0k"), ts)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyFile := filepath.Join(t.TempDir(), "private-key")
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600))
	app := []string{"--github-app-id=1", "--github-app-installation-id=2", "--github-app-private-key-file=" + keyFile}
	ts, err = parse(t, app...).tokenSource()
	require.NoError(t, err)
	assert.IsType(t, &skills.App{}, ts)

	_, err = parse(t, append(app, "--github-token=t0k")...).tokenSource()
	assert.ErrorContains(t, err, "mutually exclusive")
}

// Deprecated options keep parsing and say what replaces them.
func TestServeDeprecations(t *testing.T) {
	assert.Empty(t, parse(t).deprecations())
	assert.Equal(t, []string{"--github-token (GITHUB_TOKEN) is deprecated: read skills with the GitHub App (--github-app-id)"}, parse(t, "--github-token=t0k").deprecations())
}

func TestServeDefaults(t *testing.T) {
	o := parse(t)
	assert.Equal(t, ":8080", o.listen)
	assert.Equal(t, "/mcp", o.mcpPath)
	assert.Equal(t, 5*time.Minute, o.cacheTTL)
	assert.Equal(t, "https://api.github.com", o.githubAPIURL)
	assert.False(t, o.oauthEnabled)
}

// The token exchange needs OAuth, which validates the ID token it
// exchanges, and its options need the endpoint.
func TestServeGitHubTokenExchangeOptions(t *testing.T) {
	exchange := []string{"--github-token-exchange-endpoint=https://muster.example.com/oauth/token", "--github-token-exchange-audience=skill-manager-app", "--github-token-exchange-client-id-file=/mounted/client-id", "--github-token-exchange-client-secret-file=/mounted/client-secret"}
	_, err := parse(t, exchange...).serverConfig(slog.New(slog.DiscardHandler))
	assert.ErrorContains(t, err, "--enable-oauth")

	o := parse(t, exchange...)
	o.oauthEnabled = true
	require.NoError(t, validateGitHubExchange(o), "the client ID may come from its file")
	assert.Equal(t, "skill-manager-app", o.gitHubExchangeConfig().Audience)

	_, err = parse(t, "--github-token-exchange-audience=skill-manager-app").serverConfig(slog.New(slog.DiscardHandler))
	assert.ErrorContains(t, err, "--github-token-exchange-endpoint")
}

// skill-manager's own OAuth client of its GitHub App needs OAuth, which
// verifies the identity its grants are keyed by, and the App's client secret.
func TestServeGitHubOAuthClientOptions(t *testing.T) {
	client := []string{"--github-oauth-client-id=Iv1.skills", "--github-oauth-client-secret-file=/mounted/client-secret"}
	_, err := parse(t, client...).serverConfig(slog.New(slog.DiscardHandler))
	assert.ErrorContains(t, err, "--enable-oauth")

	o := parse(t, client...)
	o.oauthEnabled = true
	require.NoError(t, validateGitHubOAuthClient(o))

	o = parse(t, "--github-oauth-client-id=Iv1.skills")
	o.oauthEnabled = true
	assert.ErrorContains(t, validateGitHubOAuthClient(o), "--github-oauth-client-secret-file")

	_, err = parse(t, "--github-oauth-client-secret-file=/mounted/client-secret").serverConfig(slog.New(slog.DiscardHandler))
	assert.ErrorContains(t, err, "--github-oauth-client-id")
}

func TestServeGitHubGrantWait(t *testing.T) {
	assert.Equal(t, 20*time.Second, parse(t).grantWait)
	t.Setenv("SKILL_MANAGER_GITHUB_GRANT_WAIT", "15s")
	assert.Equal(t, 15*time.Second, parse(t).grantWait)
	assert.Equal(t, 5*time.Second, parse(t, "--github-grant-wait=5s").grantWait)
}

// The service token reaches the REST guard.
func TestServeServiceToken(t *testing.T) {
	dexEnvironment(t)
	t.Setenv("SKILL_MANAGER_SERVICE_TOKEN", "s3cret")
	cfg, err := parse(t, "--enable-oauth").serverConfig(slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.Equal(t, "s3cret", cfg.OAuth.ServiceToken)

	_, err = parse(t).serverConfig(slog.New(slog.DiscardHandler))
	assert.ErrorContains(t, err, "--enable-oauth", "a service token without OAuth guards nothing")
}

// The MCP endpoint's allowed hosts and trusted origins come from
// MCP_ALLOWED_HOSTS and MCP_ALLOWED_ORIGINS.
func TestServeOriginPolicy(t *testing.T) {
	t.Setenv("MCP_ALLOWED_HOSTS", "skills.example.com")
	t.Setenv("MCP_ALLOWED_ORIGINS", "https://portal.example.com")
	cfg, err := parse(t).serverConfig(slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.Equal(t, []string{"skills.example.com"}, cfg.Origins.AllowedHosts)
	assert.Equal(t, []string{"https://portal.example.com"}, cfg.Origins.TrustedOrigins)
}

// An environment value that does not parse fails the start, naming it.
func TestServeRefusesUnparsableEnvironment(t *testing.T) {
	t.Setenv("SKILL_MANAGER_OAUTH_ENABLED", "yes please")
	o, envErr := parseServe(t)
	require.Nil(t, o)
	assert.ErrorContains(t, envErr, "SKILL_MANAGER_OAUTH_ENABLED")

	t.Setenv("SKILL_MANAGER_OAUTH_ENABLED", "")
	t.Setenv("SKILL_MANAGER_CACHE_TTL", "five minutes")
	_, envErr = parseServe(t)
	assert.ErrorContains(t, envErr, "SKILL_MANAGER_CACHE_TTL")
}

// A flag wins over an unparsable environment value of its own.
func TestServeFlagWinsOverAnUnparsableEnvironment(t *testing.T) {
	t.Setenv("SKILL_MANAGER_CACHE_TTL", "5")
	cmd, o := newServe()
	require.NoError(t, cmd.Flags().Parse([]string{"--cache-ttl=5m"}))
	require.NoError(t, o.envErr())
	assert.Equal(t, 5*time.Minute, o.cacheTTL)
}

// The service token is trimmed: a Secret written with a trailing newline
// still matches.
func TestServeTrimsTheServiceToken(t *testing.T) {
	dexEnvironment(t)
	t.Setenv("SKILL_MANAGER_SERVICE_TOKEN", "s3cret\n")
	cfg, err := parse(t, "--enable-oauth").serverConfig(slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.Equal(t, "s3cret", cfg.OAuth.ServiceToken)
}

// parseServe builds the serve command and validates its environment as the
// start does.
func parseServe(t *testing.T) (*serveOptions, error) {
	t.Helper()
	cmd, o := newServe()
	require.NoError(t, cmd.Flags().Parse(nil))
	if err := o.envErr(); err != nil {
		return nil, err
	}
	return o, nil
}

func TestWarnDeprecatedOAuthOptions(t *testing.T) {
	tests := []struct {
		name     string
		options  serveOptions
		wantWarn string
	}{
		{name: "allow-private-oauth-urls set", options: serveOptions{dexAllowPrivateIP: true}, wantWarn: "--allow-private-oauth-urls (SKILL_MANAGER_OAUTH_ALLOW_PRIVATE_URLS) has no effect"},
		{name: "sso-allow-private-ips set", options: serveOptions{ssoAllowPrivateIPs: true}, wantWarn: "--sso-allow-private-ips (SSO_ALLOW_PRIVATE_IPS) has no effect"},
		{name: "none set"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			warnDeprecatedOAuthOptions(&tc.options, slog.New(slog.NewTextHandler(&output, nil)))
			if tc.wantWarn == "" {
				assert.Empty(t, output.String())
				return
			}
			assert.Contains(t, output.String(), tc.wantWarn)
		})
	}
}
