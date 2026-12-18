# Upgrade notes

What an operator has to do or decide when upgrading, newest first. The
release notes on GitHub list every change; this file covers the actions.

A section is headed with the version that ships it (`## v0.6.0 — <title>`).
A pull request that adds notes heads them `## Next — <title>`; the release
renames each `Next` to its version.

## Next — OAuth storage under `oauth.storage`

The chart renders through helm-mcp-lib 0.14.0, which moves the OAuth state
store, GitHub grants included, out of the authorization server's settings.
The old key is still read for this release and named in the install notes;
setting both fails.

| Old | New |
|---|---|
| `oauth.authorizationServer.storage.type` | `oauth.storage.type` |
| `oauth.authorizationServer.storage.valkey.*` | `oauth.storage.valkey.*` |

With `github.oauthClient`, set `oauth.storage.type: valkey`: in memory the
people's GitHub grants are lost on every restart, and the install notes warn.

## v0.7.0 — authenticated callers for REST skill resolution

Remove `--service-token` and `SKILL_MANAGER_SERVICE_TOKEN` from standalone
skill-manager deployments. With OAuth enabled, `POST /v1/resolve` requires
the person's bearer token, and private repositories require their GitHub
grant. Agent Platform installations use the Generic chart 1.x to 2.x
migration, which does not call this endpoint.

## v0.6.0 — chart rendered with helm-mcp-lib

The chart renders its Deployment, OAuth settings, Service, ServiceAccount,
HTTPRoute, ServiceMonitor, MCPServer and NetworkPolicy with
[helm-mcp-lib](https://github.com/giantswarm/helm-mcp-lib) 0.9.0, and its
values schema refuses every key below.

| Removed | Use |
|---|---|
| `oauth.baseURL` | `oauth.authorizationServer.issuer` |
| `oauth.dex.issuerURL` | `oauth.authorizationServer.openIDProvider.issuer` |
| `oauth.dex.clientID` | `oauth.authorizationServer.openIDProvider.client.id` |
| `oauth.dex.clientSecret`, `oauth.existingSecret` | `oauth.authorizationServer.openIDProvider.client.secretKeyRef` |
| `oauth.dex.caSecret` | `oauth.authorizationServer.openIDProvider.certificateAuthority.secretKeyRef` |
| `oauth.trustedAudiences` | the `audiences` of an `oauth.resourceServer.trustedIssuers` entry |
| `oauth.sso.allowPrivateIPJWKSHosts` | the `allowPrivateIPJWKSHosts` of an `oauth.resourceServer.trustedIssuers` entry |
| `oauth.dex.allowPrivateURLs`, `oauth.sso.allowPrivateIPs`, `oauth.allowPublicClientRegistration` | nothing |
| `oauth.authorizationServer.upstream.*` | `oauth.authorizationServer.openIDProvider.*` |
| `serviceToken.*` | nothing |
| `serviceMonitor.*` | `observability.metrics.serviceMonitor.*` |
| `networkPolicy.gatewayPeers`, `networkPolicy.ingressNamespaces`, `networkPolicy.metricsPeers`, `networkPolicy.metricsNamespaces` | `networkPolicy.ingress`, NetworkPolicyIngressRules |
| `networkPolicy.allowInternet`, `networkPolicy.egressCIDRs` | `networkPolicy.egress`, NetworkPolicyEgressRules |

- **Encryption key.** With `oauth.enabled`, the chart generates the OAuth
  encryption key in the Secret `<fullname>-oauth-encryption-key`, kept on
  uninstall, unless `oauth.encryptionKey.secretKeyRef` names one. `github.oauthClient`
  no longer needs it named. Where manifests are rendered offline and applied,
  name a Secret managed outside the chart.
- **muster signs in.** The MCPServer no longer forwards the person's Dex ID
  token: muster signs in to skill-manager's own authorization server and files
  the grant under the person (`grantScope: subject`). Keep `replicaCount: 1`
  for MCP sessions and in-flight grant waits. Set
  `oauth.authorizationServer.storage.type: valkey` to keep OAuth tokens and
  GitHub grants across pod restarts. Configure
  `oauth.authorizationServer.storage.valkey.username` and `keyPrefix` for a
  dedicated Valkey ACL user and key prefix. With `github.tokenExchange`, the MCPServer names its
  `audience` under `auth.providerApps` only while
  `muster.mcpServer.auth.forwardToken` is true. muster's broker exchanges
  only the person's ID token, so MCP calls through muster no longer read
  muster's GitHub grant: with `github.oauthClient`, the person is asked once
  to connect GitHub to skill-manager; the REST API's callers, which forward
  the ID token, keep using muster's grant.
- **Trusted audiences.** The Dex entry the chart builds accepts ID tokens for
  the OpenID Provider's client ID and `global.identity.kubernetes.audiences`;
  `muster.mcpServer.auth.requiredAudiences` defaults to the latter.
- **Files and variables.** OAuth files are mounted below `/etc/mcp-oauth`. The
  downward-API variables are `POD_NAMESPACE`, `POD_NAME` and `NODE_NAME`, and
  `GOMEMLIMIT` and `GOGC` are set from `goSettings`. The container's
  resources are helm-mcp-lib's defaults.

## v0.5.0 — chart values on model-manager's layout

The chart takes mcp-oauth's value names for MCP servers (`oauth.resourceServer`,
`oauth.authorizationServer`). The old names keep working, deprecated; the install
notes list each old name a release sets. Move to the new names before the release
that removes the old ones.

| Old | New |
|---|---|
| `oauth.baseURL` | `oauth.authorizationServer.issuer` |
| `oauth.dex.issuerURL` | `oauth.authorizationServer.upstream.issuer` |
| `oauth.dex.clientID` | `oauth.authorizationServer.upstream.client.id` |
| `oauth.dex.clientSecret`, `oauth.existingSecret` | `oauth.authorizationServer.upstream.client.secretKeyRef` |
| `oauth.dex.caSecret` | `oauth.authorizationServer.upstream.certificateAuthority.secretKeyRef` |
| `oauth.trustedAudiences` | the `audiences` of an `oauth.resourceServer.trustedIssuers` entry |
| `oauth.sso.allowPrivateIPJWKSHosts` | the `allowPrivateIPJWKSHosts` of an `oauth.resourceServer.trustedIssuers` entry |
| `oauth.allowPublicClientRegistration` | nothing: MCP clients register with client ID metadata documents |
| `oauth.dex.allowPrivateURLs`, `oauth.sso.allowPrivateIPs` | nothing: they have no effect |
| `networkPolicy.ingressNamespaces` | a `networkPolicy.gatewayPeers` entry with a `namespaceSelector` |
| `networkPolicy.metricsNamespaces` | a `networkPolicy.metricsPeers` entry |

- **Configuration through `OAUTH_*` variables.** The chart renders mcp-oauth's
  `OAUTH_*` variables instead of the flags, and mounts the Dex client secret as a
  file instead of `DEX_CLIENT_SECRET`. Dex becomes an `OAUTH_TRUSTED_ISSUERS`
  entry marked as the OpenID Provider, accepting the same audiences. Outside the
  chart, the old flags and variables (`--oauth-base-url`, `--dex-*`,
  `--oauth-trusted-audiences`, `--sso-allow-private-ip-jwks-hosts`,
  `--allow-public-client-registration` and their variables) keep working, log a
  warning naming the replacement, and lose to an `OAUTH_*` variable.
- **Trusted issuers and a private Dex.** The entry the chart builds for Dex lists
  the issuer host in `allowPrivateIPJWKSHosts`. An entry you write in
  `oauth.resourceServer.trustedIssuers` is used as written: list a private JWKS
  host in it, or every forwarded token is refused with 401.
- **No authorization server of its own.** When every caller brings a token from a
  trusted issuer, as muster, agent-manager and the portal do, set
  `oauth.authorizationServer.enabled: false` and list that issuer in
  `oauth.resourceServer.authorizationServers`. The Dex client and its secret are
  then not needed. `oauth.authorizationServer.issuer` stays set: it is the
  server's public URL.
- **Token introspection.** `/oauth/introspect` is no longer served. Set
  `OAUTH_ENABLE_INTROSPECTION_ENDPOINT=true` in `extraEnv` if a client uses it.
- **Who may reach the server.** The NetworkPolicy admits muster, agentgateway
  and agent-manager in the release namespace (`networkPolicy.gatewayPeers`)
  instead of every pod there, and the `alloy-metrics` scraper in `kube-system`
  (`networkPolicy.metricsPeers`) instead of every pod in `kube-system`. A caller
  in the release namespace with another `app.kubernetes.io/name` needs a
  `gatewayPeers` entry. Namespaces listed in the deprecated
  `ingressNamespaces` and `metricsNamespaces` stay admitted.
- **ServiceMonitor tenant.** `serviceMonitor.labels` defaults to
  `observability.giantswarm.io/tenant: giantswarm`, and a ServiceMonitor without
  that label fails to render.
- **HTTPRoute.** `httpRoute.*` renders an optional Gateway API route, off by
  default.
- **Stateless endpoint.** `/mcp` hands out no `Mcp-Session-Id`; any replica
  answers any request.
- **Browser and proxy access.** `/mcp` refuses cross-origin browser requests and,
  on a loopback listener, a foreign `Host`. A proxy in the same pod that keeps the
  public host needs `mcp.allowedHosts`; a web application on another origin
  needs `mcp.allowedOrigins`.
