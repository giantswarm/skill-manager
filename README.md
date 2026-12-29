# skill-manager

OAuth client registration: CIMD is enabled by default. DCR is deprecated by MCP
2026-07-28 and remains a compatibility fallback. See
[registration, consent, egress and TLS configuration](docs/oauth-client-registration.md).


Owns the Agent Platform's skill sources: lists their skills and pins skills and plugins to commits and digests, for the person asking. One MCP server behind muster and a REST API for agent-manager and the portal.

- Tools: [docs/tools.md](docs/tools.md)
- REST API: [docs/api.md](docs/api.md)
- Sources on github.com and self-managed GitLab: [docs/git-hosts.md](docs/git-hosts.md)
- Configuration: the chart's [values](helm/skill-manager/values.yaml) — `sources`, `github`, `gitHosts`, `cacheTTL`, `oci`, and the `oauth`, `muster.mcpServer` and workload values of [helm-mcp-lib](https://github.com/giantswarm/helm-mcp-lib).
- Upgrading: see [UPGRADE.md](UPGRADE.md) for what each release asks of an operator.
- OAuth: mcp-oauth's `OAUTH_*` variables, rendered from `oauth.resourceServer` and `oauth.authorizationServer`. The MCP endpoint is stateless, except 2025-11-25 sessions with `github.oauthClient` or an OAuth client in `gitHosts` (bound to their caller); `MCP_ALLOWED_HOSTS` and `MCP_ALLOWED_ORIGINS` (`mcp.allowedHosts`, `mcp.allowedOrigins`) admit a proxy's host and browser origins.
