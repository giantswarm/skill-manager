package cmd

import (
	"errors"
	"log/slog"
	"os"
	"strconv"

	"github.com/giantswarm/mcp-oauth/oauthconfig"
)

// deprecatedOAuthOption is a flag whose setting mcp-oauth's OAUTH_* variable
// Replacement holds. Env is the variable that also sets the flag, if any.
type deprecatedOAuthOption struct {
	Flag        string
	Env         string
	Replacement string
}

// oauthEnvironment returns the OAUTH_* values oauthconfig reads in addition
// to the environment: each deprecated option's value under its replacement,
// then skill-manager's defaults. A variable lookup finds wins over both. The
// second result lists the deprecated options in use.
func oauthEnvironment(o *serveOptions, lookup func(string) (string, bool)) (map[string]string, []deprecatedOAuthOption) {
	set := map[string]string{}
	var deprecated []deprecatedOAuthOption
	present := func(name string) bool {
		if _, ok := set[name]; ok {
			return true
		}
		for _, candidate := range []string{name, name + "_FILE"} {
			if v, ok := lookup(candidate); ok && v != "" {
				return true
			}
		}
		return false
	}
	value := func(name string) string {
		if v, ok := set[name]; ok {
			return v
		}
		v, _ := lookup(name)
		return v
	}

	authorizationServer := true
	if raw, ok := lookup("OAUTH_ENABLE_AUTHORIZATION_SERVER"); ok {
		if parsed, err := strconv.ParseBool(raw); err == nil {
			authorizationServer = parsed
		}
	}
	publicRegistration := ""
	if o.allowPublicClientRegistration {
		publicRegistration = "true"
	}
	for _, option := range []struct {
		deprecatedOAuthOption
		value string
	}{
		{deprecatedOAuthOption{"oauth-base-url", "SKILL_MANAGER_OAUTH_BASE_URL", "OAUTH_ISSUER"}, o.oauthBaseURL},
		{deprecatedOAuthOption{"dex-issuer-url", "DEX_ISSUER_URL", "OAUTH_DEX_ISSUER_URL"}, o.dexIssuerURL},
		{deprecatedOAuthOption{"dex-client-id", "DEX_CLIENT_ID", "OAUTH_DEX_CLIENT_ID"}, o.dexClientID},
		{deprecatedOAuthOption{"dex-client-secret", "DEX_CLIENT_SECRET", "OAUTH_DEX_CLIENT_SECRET"}, o.dexClientSecret},
		{deprecatedOAuthOption{"dex-ca-file", "DEX_CA_FILE", "OAUTH_DEX_CA_FILE"}, o.dexCAFile},
		{deprecatedOAuthOption{"oauth-trusted-audiences", "", "OAUTH_TRUSTED_AUDIENCES"}, o.oauthTrustedAudiences},
		{deprecatedOAuthOption{"sso-allow-private-ip-jwks-hosts", "SSO_ALLOW_PRIVATE_IP_JWKS_HOSTS", "OAUTH_ALLOW_PRIVATE_IP_JWKS_HOSTS"}, o.ssoAllowPrivateIPJWKSHosts},
		{deprecatedOAuthOption{"allow-public-client-registration", "SKILL_MANAGER_OAUTH_ALLOW_PUBLIC_REGISTRATION", "OAUTH_ALLOW_PUBLIC_CLIENT_REGISTRATION"}, publicRegistration},
	} {
		// The flag's default is the replacement itself when Env is empty.
		if option.value == "" || option.value == value(option.Replacement) {
			continue
		}
		deprecated = append(deprecated, option.deprecatedOAuthOption)
		if !present(option.Replacement) {
			set[option.Replacement] = option.value
		}
	}

	// mcp-oauth refuses OAUTH_PROVIDER with the authorization server off.
	if authorizationServer && !present("OAUTH_PROVIDER") {
		set["OAUTH_PROVIDER"] = "dex"
	}
	if !present("OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS") {
		set["OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS"] = "true"
	}
	return set, deprecated
}

// loadOAuthSettings reads mcp-oauth's settings from the OAUTH_* variables,
// with the values deprecated options and skill-manager's defaults supply laid
// over the process environment. The environment is not written.
func loadOAuthSettings(o *serveOptions, log *slog.Logger) (oauthconfig.Settings, error) {
	set, deprecated := oauthEnvironment(o, os.LookupEnv)
	for _, option := range deprecated {
		source := "--" + option.Flag
		if option.Env != "" {
			source += " (" + option.Env + ")"
		}
		log.Warn(source+" is deprecated and will be removed in a later release: set "+option.Replacement,
			"replacement", option.Replacement)
	}
	lookup := func(name string) (string, bool) {
		if value, ok := set[name]; ok {
			return value, true
		}
		return os.LookupEnv(name)
	}
	settings, err := oauthconfig.SettingsFromLookup("OAUTH_", lookup)
	if err != nil {
		return oauthconfig.Settings{}, err
	}
	// GitHub issues no ID token, and every caller is named by one.
	if settings.GitHub != nil {
		return oauthconfig.Settings{}, errors.New("OAUTH_PROVIDER=github is not supported: use dex or google, which issue OpenID Connect ID tokens")
	}
	return settings, nil
}
