package cmd

import (
	"bytes"
	"log/slog"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOAuthEnvironment(t *testing.T) {
	tests := []struct {
		name           string
		options        serveOptions
		environment    map[string]string
		wantSet        map[string]string
		wantDeprecated []string
	}{
		{
			name:        "OAUTH_* only: skill-manager's defaults fill the gaps",
			environment: map[string]string{"OAUTH_ISSUER": "https://sm.example.com", "OAUTH_DEX_ISSUER_URL": "https://dex.example.com"},
			wantSet:     map[string]string{"OAUTH_PROVIDER": "dex", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true"},
		},
		{
			name: "deprecated options map to their replacements",
			options: serveOptions{oauthBaseURL: "https://sm.example.com", dexIssuerURL: "https://dex.example.com",
				dexClientID: "skill-manager", dexClientSecret: "secret", dexCAFile: "/ca/ca.crt", oauthTrustedAudiences: "agent-platform,kubernetes",
				ssoAllowPrivateIPJWKSHosts: "keys.internal", allowPublicClientRegistration: true},
			wantSet: map[string]string{
				"OAUTH_ISSUER": "https://sm.example.com", "OAUTH_PROVIDER": "dex", "OAUTH_DEX_ISSUER_URL": "https://dex.example.com",
				"OAUTH_DEX_CLIENT_ID": "skill-manager", "OAUTH_DEX_CLIENT_SECRET": "secret", "OAUTH_DEX_CA_FILE": "/ca/ca.crt",
				"OAUTH_TRUSTED_AUDIENCES": "agent-platform,kubernetes", "OAUTH_ALLOW_PRIVATE_IP_JWKS_HOSTS": "keys.internal",
				"OAUTH_ALLOW_PUBLIC_CLIENT_REGISTRATION": "true", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true",
			},
			wantDeprecated: []string{"oauth-base-url", "dex-issuer-url", "dex-client-id", "dex-client-secret", "dex-ca-file",
				"oauth-trusted-audiences", "sso-allow-private-ip-jwks-hosts", "allow-public-client-registration"},
		},
		{
			name:    "an OAUTH_* variable wins over the deprecated option, which is still reported",
			options: serveOptions{dexIssuerURL: "https://old.example.com", dexClientSecret: "old"},
			environment: map[string]string{"OAUTH_DEX_ISSUER_URL": "https://new.example.com", "OAUTH_DEX_CLIENT_SECRET_FILE": "/secret",
				"OAUTH_PROVIDER": "dex", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "false"},
			wantSet:        map[string]string{},
			wantDeprecated: []string{"dex-issuer-url", "dex-client-secret"},
		},
		{
			name:        "trusted audiences read from their own variable are not a deprecated option",
			options:     serveOptions{oauthTrustedAudiences: "agent-platform"},
			environment: map[string]string{"OAUTH_TRUSTED_AUDIENCES": "agent-platform"},
			wantSet:     map[string]string{"OAUTH_PROVIDER": "dex", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true"},
		},
		{
			name:        "no provider default with the authorization server off",
			environment: map[string]string{"OAUTH_ENABLE_AUTHORIZATION_SERVER": "false"},
			wantSet:     map[string]string{"OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(name string) (string, bool) {
				v, ok := tc.environment[name]
				return v, ok
			}
			set, deprecated := oauthEnvironment(&tc.options, lookup)
			assert.Equal(t, tc.wantSet, set)
			var flags []string
			for _, option := range deprecated {
				flags = append(flags, option.Flag)
			}
			assert.Equal(t, tc.wantDeprecated, flags)
		})
	}
}

func TestLoadOAuthSettingsFromDeprecatedOptions(t *testing.T) {
	clearOAuthEnvironment(t)
	var output bytes.Buffer
	settings, err := loadOAuthSettings(&serveOptions{oauthBaseURL: "https://sm.example.com", dexIssuerURL: "https://dex.example.com",
		dexClientID: "skill-manager", dexClientSecret: "dex-secret-value", oauthTrustedAudiences: "agent-platform",
		ssoAllowPrivateIPJWKSHosts: "keys.internal.example, jwks.internal.example"},
		slog.New(slog.NewTextHandler(&output, nil)))
	require.NoError(t, err)
	require.NotNil(t, settings.Dex)
	assert.Equal(t, "https://dex.example.com", settings.Dex.IssuerURL)
	assert.Equal(t, "https://sm.example.com/oauth/callback", settings.Dex.RedirectURL)
	assert.Equal(t, "https://sm.example.com", settings.Server.Issuer)
	assert.Equal(t, []string{"agent-platform"}, settings.Server.TrustedAudiences)
	assert.Equal(t, []string{"keys.internal.example", "jwks.internal.example"}, settings.Server.AllowPrivateIPJWKSHosts)
	assert.True(t, settings.Server.EnableClientIDMetadataDocuments)
	assert.Contains(t, output.String(), "--dex-issuer-url (DEX_ISSUER_URL) is deprecated and will be removed in a later release: set OAUTH_DEX_ISSUER_URL")
	assert.NotContains(t, output.String(), "dex-secret-value", "no secret value is logged")
	assert.Empty(t, os.Getenv("OAUTH_DEX_ISSUER_URL"), "the environment is not written")
	assert.Empty(t, os.Getenv("OAUTH_PROVIDER"), "the environment is not written")
}

func TestLoadOAuthSettingsRefusesGitHub(t *testing.T) {
	clearOAuthEnvironment(t)
	for name, value := range map[string]string{"OAUTH_ISSUER": "https://sm.example.com", "OAUTH_PROVIDER": "github",
		"OAUTH_GITHUB_CLIENT_ID": "id", "OAUTH_GITHUB_CLIENT_SECRET": "secret", "OAUTH_GITHUB_REDIRECT_URL": "https://sm.example.com/oauth/callback"} {
		t.Setenv(name, value)
	}
	_, err := loadOAuthSettings(&serveOptions{}, slog.New(slog.DiscardHandler))
	require.ErrorContains(t, err, "OAUTH_PROVIDER=github is not supported")
}

// clearOAuthEnvironment empties the OAUTH_* variables loadOAuthSettings reads,
// so each test starts from none and its own settings do not leak.
func clearOAuthEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"OAUTH_ISSUER", "OAUTH_PROVIDER", "OAUTH_DEX_ISSUER_URL", "OAUTH_DEX_CLIENT_ID", "OAUTH_DEX_CLIENT_SECRET",
		"OAUTH_DEX_CA_FILE", "OAUTH_TRUSTED_AUDIENCES", "OAUTH_TRUSTED_ISSUERS", "OAUTH_ALLOW_PRIVATE_IP_JWKS_HOSTS",
		"OAUTH_ALLOW_PUBLIC_CLIENT_REGISTRATION", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS", "OAUTH_ENABLE_AUTHORIZATION_SERVER",
		"OAUTH_AUTHORIZATION_SERVERS"} {
		t.Setenv(name, "")
	}
}

// dexEnvironment sets the OAUTH_* variables of a Dex-backed resource server.
func dexEnvironment(t *testing.T) {
	t.Helper()
	clearOAuthEnvironment(t)
	for name, value := range map[string]string{"OAUTH_ISSUER": "https://sm.example.com", "OAUTH_DEX_ISSUER_URL": "https://dex.example.com",
		"OAUTH_DEX_CLIENT_ID": "skill-manager", "OAUTH_DEX_CLIENT_SECRET": "secret", "OAUTH_TRUSTED_AUDIENCES": "agent-platform"} {
		t.Setenv(name, value)
	}
}

// The environment the chart renders with oauth.authorizationServer.enabled
// false loads: no provider, no Dex client, only the trusted issuer.
func TestLoadOAuthSettingsResourceServerOnly(t *testing.T) {
	clearOAuthEnvironment(t)
	for name, value := range map[string]string{
		"OAUTH_ISSUER":                      "https://sm.example.com",
		"OAUTH_ENABLE_AUTHORIZATION_SERVER": "false",
		"OAUTH_AUTHORIZATION_SERVERS":       "https://dex.example.com",
		"OAUTH_TRUSTED_ISSUERS":             `[{"issuer":"https://dex.example.com","jwksURI":"https://dex.example.com/keys","audiences":["agent-platform"],"openIDProvider":true}]`,
	} {
		t.Setenv(name, value)
	}
	settings, err := loadOAuthSettings(&serveOptions{}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.True(t, settings.Server.DisableAuthorizationServer)
	assert.Nil(t, settings.Dex)
	require.Len(t, settings.TrustedIssuers, 1)
	assert.True(t, settings.TrustedIssuers[0].OpenIDProvider)
}
