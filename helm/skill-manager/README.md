# skill-manager

CIMD is enabled by default. DCR is deprecated by MCP 2026-07-28 and remains a
compatibility fallback; see the [OAuth registration guide](../../docs/oauth-client-registration.md).

Owns the Agent Platform's skill sources, lists their skills and pins skills and plugins to commits, as one MCP server behind muster and a REST API

**Homepage:** <https://github.com/giantswarm/skill-manager>

## Source Code

* <https://github.com/giantswarm/skill-manager>

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| replicaCount | int | `1` | Number of replicas. Without `github.oauthClient` the server keeps no MCP session state and every replica validates forwarded Dex tokens, so two or more are fine for muster, agent-manager and the portal; each keeps its own discovery cache. Tokens the server issues itself (a client signing in to it directly) live in one replica's memory and fail on another. With `github.oauthClient` it must be 1: the GitHub grants and the 2025-11-25 MCP sessions live in that replica's memory. |
| revisionHistoryLimit | int | `3` | Number of old ReplicaSets retained for rollback. |
| image.registry | string | `"gsoci.azurecr.io"` | Image registry. |
| image.repository | string | `"giantswarm/skill-manager"` | Image repository. |
| image.pullPolicy | string | `"IfNotPresent"` | Image pull policy. |
| image.tag | string | `""` | Image tag. Defaults to the chart appVersion. |
| imagePullSecrets | list | `[]` | Image pull secrets. |
| nameOverride | string | `""` | Override the chart name. |
| fullnameOverride | string | `""` | Override the fully qualified release name. |
| global | object | `{}` |  |
| sources | list | `[]` | The skill sources: each a github.com repository URL or `{url, ref, path, readOnly}`. `ref` is a branch, tag or commit (empty: the default branch): what discovery reads and what a skill of the source without its own ref pins. `path` is the directory scanned (empty: the whole repository). `readOnly` is reported, not enforced. A repository given twice needs paths that do not contain each other. |
| github.enabled | bool | `false` | Private skill repositories, checked as the person: GitHub decides whether they can read one. The MCP tools and the REST API take the person's user token of skill-manager's GitHub App for a private repository only and ask GitHub as them: skill-manager's own grant (`oauthClient`), then muster's (`tokenExchange`). Needs one of them. Off: both are refused, and private repositories are refused. |
| github.apiUrl | string | `"https://api.github.com"` | GitHub API base URL: discovery, pinning, the person's access to a private repository. |
| github.tokenExchange.tokenEndpoint | string | `""` | RFC 8693 token endpoint (muster's broker) that releases the person's user token of skill-manager's GitHub App when a private repository needs it; `GET /repos/{owner}/{repo}` as the person then decides. Listings never ask for it: without the grant they leave out the private sources and name `audience` under `grantRequired`; pinning or reading a private skill answers `grant_required`. Needs `github.enabled` and `oauth.enabled`. Empty: off. |
| github.tokenExchange.audience | string | `""` | RFC 8693 audience that releases the grant, also the App named in the `grant_required` answer and in the MCPServer's `auth.providerApps`. Required with `tokenEndpoint`. |
| github.tokenExchange.clientID | string | `""` | Confidential client ID at the broker. Empty: read from the Secret's `client-id` key. |
| github.tokenExchange.clientSecret | string | `""` | Client secret, rendered into the Secret `<fullname>-github-token-exchange`; prefer `existingSecret`. |
| github.tokenExchange.existingSecret | string | `""` | Existing Secret in the release namespace with `client-secret` (and `client-id` when `clientID` is empty). |
| github.tokenExchange.caSecretName | string | `""` | Optional existing Secret with `ca.crt` for the broker's private CA. |
| github.oauthClient.clientID | string | `""` | Client ID of skill-manager's GitHub App, of which skill-manager is the OAuth client (RFC 6749): it keeps each person's grant of the App, and asks for a missing one with a URL mode elicitation of its connect URL, `<oauth issuer>/connect/github`, where the person signs in as themselves and authorizes the App. Register `<oauth issuer>/connect/github/redirection` as the App's callback URL. With `tokenExchange` too, muster's grant is used when skill-manager holds none. Grants are kept in memory, so `replicaCount` must be 1 and a restart asks again. A 2025-11-25 MCP session is then kept, bound to its caller, so the URL mode elicitation its initialize declared reaches the call. A call retried after the person accepted the elicitation waits for the grant up to `muster.mcpServer.timeout` less 10 seconds. Needs `github.enabled`, `oauth.enabled`, `oauth.authorizationServer.enabled` and `oauth.encryptionKey`. Empty: off. |
| github.oauthClient.existingSecret | string | `""` | Existing Secret in the release namespace with the App's `client-secret`. Required with `clientID`. |
| github.app.secretName | string | `""` | Existing Secret in the release namespace of skill-manager's read-only GitHub App, with the keys `app-id`, `installation-id` and `private-key` (PEM): skills are discovered and pinned with the App's installation tokens, at the App's rate limit. Mutually exclusive with `tokenSecret`. Empty (and no `tokenSecret`): anonymous, public repositories only. |
| github.tokenSecret.name | string | `""` | Deprecated: prefer `app`. Existing Secret in the release namespace with a static GitHub token skills are read with. |
| github.tokenSecret.key | string | `"token"` | Key of the token in that Secret. |
| cacheTTL | string | `"5m"` | How long a source's discovered skills and head commit are reused. A failed read is retried after 30 seconds and keeps the last good listing. |
| oci.registries | list | `["gsoci.azurecr.io","gsociprivate.azurecr.io"]` | The registries (host or host:port) an OCI skill or plugin may come from. No other registry, and none by IP address, is asked; a token realm must be on the registry or another listed host. Empty: no OCI skills. |
| serviceToken.secretName | string | `""` | Existing Secret in the release namespace with a bearer the REST API admits as the platform's own caller, no person, for agent-manager's `migrate`; no readability check applies to it. Needs `oauth.enabled`. Empty: none. |
| serviceToken.key | string | `"token"` | Key of the token in that Secret. |
| mcp.path | string | `"/mcp"` | MCP endpoint path. |
| mcp.allowedHosts | list | `[]` | Host header values the MCP endpoint answers besides its own address (`MCP_ALLOWED_HOSTS`): list the public host name when a proxy in the same pod forwards to it and keeps that host. Empty: every Host, except that a request arriving on a loopback listener needs a loopback host. |
| mcp.allowedOrigins | list | `[]` | Browser origins (`https://host[:port]`) trusted to call the MCP endpoint from another origin (`MCP_ALLOWED_ORIGINS`). Empty: same-origin browsers and clients without browser headers (muster, agent-manager) only. |
| oauth.enabled | bool | `false` | Make skill-manager an OAuth 2.1 resource server (mcp-oauth): the MCP endpoint and the REST API require a bearer token, and every call carries the caller. muster forwards the session's ID token (`muster.mcpServer.auth`); agent-manager and the portal forward the person's. They are accepted from the provider people sign in with (`resourceServer.trustedIssuers`). Off: no authentication at all, and private repositories are refused; only for a server nothing but a trusted proxy can reach. Off by default only because it needs the installation's Dex: the `agent-platform` meta chart turns it on. |
| oauth.encryptionKey.secretKeyRef | object | `{"key":"encryption-key","name":""}` | Secret key with a 32-byte key (`openssl rand -base64 32`), read as `OAUTH_ENCRYPTION_KEY_FILE`: it seals the requestState of URL elicitations and, under keys derived from it, the GitHub grants and the connect flow's state. Required with `github.oauthClient`. |
| oauth.resourceServer.resource | string | `""` | The main protected resource, by its full URL (`OAUTH_RESOURCE`). Empty uses the issuer. |
| oauth.resourceServer.additionalResources | list | `[]` | Further protected resources on the same origin, each by its full URL (`OAUTH_ADDITIONAL_RESOURCES`). The REST API and the MCP endpoint are always protected resources. |
| oauth.resourceServer.authorizationServers | list | `[]` | Issuer identifiers the resource metadata advertises (`OAUTH_AUTHORIZATION_SERVERS`, RFC 9728 `authorization_servers`): this server's issuer or a trusted issuer. Empty advertises this server's issuer; required with `authorizationServer.enabled` false, since MCP clients find the authorization server here. |
| oauth.resourceServer.trustedIssuers | list | `[]` | The issuers whose JWTs are accepted (`OAUTH_TRUSTED_ISSUERS`). A trust anchor: set it only from the release's own values or a GitOps-managed ConfigMap that only installation administrators write. Each entry: `issuer`, `jwksURI` and `audiences` (required), `subjectClaim` (`sub` or `email`), `acceptedTypHeaders`, `allowedClaims`, `allowPrivateIPJWKSHosts`, `openIDProvider` (true for the provider people sign in with, whose bearers are their ID tokens), and `certificateAuthority` with a `secretKeyRef` or `configMapKeyRef` (`name`, `key`). Empty trusts the provider people sign in with (`authorizationServer.upstream`) as `openIDProvider`: its ID tokens are accepted as bearer tokens, a deviation from MCP's audience rule until per-backend tokens (ID-JAG, giantswarm/giantswarm#39102). They are accepted for the client people sign in with (`authorizationServer.upstream.client.id`, or the deprecated `oauth.trustedAudiences`) and `muster.mcpServer.auth.requiredAudiences`, in that order and without duplicates. |
| oauth.resourceServer.requireResourceAccessTokens | bool | `false` | Accept only tokens whose audience names this server's resource (`OAUTH_REQUIRE_RESOURCE_ACCESS_TOKENS`), as MCP requires. Off while the platform forwards ID tokens (giantswarm/giantswarm#39102). |
| oauth.authorizationServer.enabled | bool | `true` | Run the authorization server. Off makes skill-manager a resource server only (`OAUTH_ENABLE_AUTHORIZATION_SERVER=false`): no client secret is needed. |
| oauth.authorizationServer.issuer | string | `""` | Public base URL of this server, the issuer of its tokens and metadata (`OAUTH_ISSUER`; https, or http on loopback). Empty uses the deprecated `oauth.baseURL`, else `https://<fullname>.<global.domain>`. |
| oauth.authorizationServer.upstream.type | string | `"dex"` | The OpenID Provider people sign in with (`OAUTH_PROVIDER`). |
| oauth.authorizationServer.upstream.issuer | string | `""` | Dex issuer URL. Empty uses the deprecated `oauth.dex.issuerURL`, else `global.identity.issuerUrl`. |
| oauth.authorizationServer.upstream.client.id | string | `""` | OAuth client ID at the provider. Empty uses the deprecated `oauth.dex.clientID`, else `global.identity.clientId`. |
| oauth.authorizationServer.upstream.client.secretKeyRef | object | `{"key":"client-secret","name":""}` | Secret key with the client secret, mounted as a file. Empty name uses the deprecated `oauth.existingSecret` (key `dex-client-secret`), else `global.identity.existingSecret`, else a Secret from the deprecated `oauth.dex.clientSecret`. |
| oauth.authorizationServer.upstream.certificateAuthority.secretKeyRef | object | `{"key":"ca.crt","name":""}` | Secret key with the CA of a Dex that serves a private certificate (`OAUTH_DEX_CA_FILE`). Empty name uses the deprecated `oauth.dex.caSecret`, else `global.identity.ca`. |
| oauth.authorizationServer.dynamicClientRegistration.enabled | bool | `true` | Serve RFC 7591 dynamic client registration (`OAUTH_ENABLE_DYNAMIC_CLIENT_REGISTRATION`). MCP 2026-07-28 deprecates it in favour of client ID metadata documents; it stays on for clients that still register this way. |
| oauth.authorizationServer.dynamicClientRegistration.initialAccessToken.secretKeyRef | object | `{"key":"token","name":""}` | Secret key with the RFC 7591 initial access token a registration must present (`OAUTH_INITIAL_ACCESS_TOKEN_FILE`). |
| oauth.authorizationServer.clientIDMetadataDocuments.enabled | bool | `true` | Accept URL client IDs (client ID metadata documents) (`OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS`). |
| oauth.authorizationServer.storage.type | string | `"memory"` | Token storage (`OAUTH_STORAGE_BACKEND`). Memory loses every session on restart and is not shared between replicas. |
| oauth.baseURL | string | `""` | Deprecated: use `authorizationServer.issuer`. |
| oauth.dex.issuerURL | string | `""` | Deprecated: use `authorizationServer.upstream.issuer`. |
| oauth.dex.clientID | string | `""` | Deprecated: use `authorizationServer.upstream.client.id`. |
| oauth.dex.clientSecret | string | `""` | Deprecated: use `authorizationServer.upstream.client.secretKeyRef`. |
| oauth.dex.allowPrivateURLs | bool | `false` | Deprecated, no effect, not passed to the server: the Dex client reaches private addresses and follows HTTP_PROXY, HTTPS_PROXY and NO_PROXY without it. Remove it from your values; the key goes away in a later release. |
| oauth.dex.caSecret | object | `{"key":"ca.crt","name":""}` | Deprecated: use `authorizationServer.upstream.certificateAuthority`. |
| oauth.existingSecret | string | `""` | Deprecated: use `authorizationServer.upstream.client.secretKeyRef`. Existing Secret with the Dex client secret under `dex-client-secret`. |
| oauth.trustedAudiences | list | `[]` | Deprecated: list the provider in `resourceServer.trustedIssuers` with these `audiences`. The OAuth client IDs whose ID tokens of the provider people sign in with are accepted. |
| oauth.sso.allowPrivateIPs | bool | `false` | Deprecated, no effect, not passed to the server: the issuer host of the configured provider may resolve to a private address for its JWKS without it; list any other JWKS host in allowPrivateIPJWKSHosts. Remove it from your values; the key goes away in a later release. |
| oauth.sso.allowPrivateIPJWKSHosts | list | `[]` | Deprecated: list the provider in `resourceServer.trustedIssuers` with these `allowPrivateIPJWKSHosts`. Hosts, other than the issuer's own, whose JWKS may resolve to an RFC 1918 or RFC 4193 address. |
| oauth.allowPublicClientRegistration | bool | `false` | Deprecated, removed in a later release: accept dynamic client registration without an initial access token, public clients included (labs only). MCP clients register with client ID metadata documents. |
| muster.mcpServer.enabled | bool | `false` | Register this server with muster by rendering an `mcpservers.muster.giantswarm.io` CR in the release namespace. Tools then appear as `x_<name>_<tool>`. |
| muster.mcpServer.name | string | `"skill-manager"` | MCPServer CR name (drives the tool prefix). |
| muster.mcpServer.displayName | string | `"Skill Manager"` | Name the Dev Portal shows for this server, rendered as the MCPServer's `ui.giantswarm.io/display-name` annotation. Empty renders no annotation. |
| muster.mcpServer.autoStart | bool | `true` | Start the server connection when muster initializes. |
| muster.mcpServer.description | string | `"Skill sources of this installation, their skills and the pins agents mount them by, for the Agent Platform"` | Human-readable description shown by muster. |
| muster.mcpServer.labels | object | `{}` | Extra labels on the MCPServer CR. |
| muster.mcpServer.approval | object | `{"rule":"Allow","tools":{"get_skill":"Allow","get_skill_file":"Allow","list_skill_sources":"Allow","list_skills":"Allow","resolve_skills":"Allow"}}` | The connector's tool approval (the MCPServer's `spec.approval`). Every tool of this release is listed explicitly ("Allow all" preset: a platform management server), so the connector arrives reviewed. `rule` covers tools without their own entry, new ones included. Values: Allow | Ask | Block (Block hides and refuses). Override per tool in installation values; `null` renders none (`{}` does not: Helm merges it into the default) and the connector runs every tool, shown as not reviewed. On a governed platform muster asks an agent caller before every tool not on its safe list, whatever these settings say; on a trusted platform these settings apply. Needs a muster whose MCPServer CRD carries `spec.approval`. Details: https://github.com/giantswarm/agent-platform/blob/main/docs/tool-approval.md |
| muster.mcpServer.timeout | int | `30` | How long muster waits for a tool's answer, in seconds (the MCPServer's `spec.timeout`, 1 to 300): muster's default. |
| muster.mcpServer.auth | object | `{"forwardToken":true,"requiredAudiences":[]}` | How muster authenticates to this server; rendered only with `oauth.enabled`. `forwardToken` makes muster forward the session's Dex id_token byte-identical (the SSO path this chart trusts through its trusted audiences); with `github.tokenExchange` the CR also lists its `audience` under `auth.providerApps`. `requiredAudiences` are extra audiences that token must carry — the Dex cross-client audience the kube-apiserver trusts (`dex-k8s-authenticator` on Giant Swarm clusters; agentlab's is `kubernetes`); muster requests them at login, so users re-login after a change. They are trusted as bearer audiences by construction, since the server's trusted audiences are `oauth.trustedAudiences` plus this list. |
| networkPolicy.enabled | bool | `true` | Create a Kubernetes NetworkPolicy for the pod. |
| networkPolicy.gatewayPeers | list | `[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"muster"}}},{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"agentgateway"}}},{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"agent-manager"}}}]` | NetworkPolicy peers allowed to reach the MCP endpoint and the REST API: muster, agentgateway and agent-manager. Pod selectors alone match the release namespace; add a `namespaceSelector` for a caller elsewhere. |
| networkPolicy.ingressNamespaces | list | `[]` | Deprecated: list a `gatewayPeers` entry with a `namespaceSelector`. Namespaces whose every pod may reach the API (label kubernetes.io/metadata.name), in addition to `gatewayPeers`. |
| networkPolicy.allowInternet | bool | `true` | Allow egress on 443 to every destination: GitHub, OCI registries and an external Dex. Vanilla NetworkPolicy cannot select by name; narrow with egressCIDRs instead when the addresses are known. With `oauth.enabled`, Dex's own port is opened from its issuer URL as well: its namespace for an in-cluster `<svc>.<namespace>.svc` host (e.g. port 5556), every address otherwise. |
| networkPolicy.egressCIDRs | list | `[]` | Extra egress CIDRs. |
| networkPolicy.metricsPeers | list | `[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"kube-system"}},"podSelector":{"matchLabels":{"app.kubernetes.io/instance":"alloy-metrics","app.kubernetes.io/name":"alloy"}}}]` | NetworkPolicy peers allowed to scrape the metrics port, when `observability.metrics.enabled`. |
| networkPolicy.metricsNamespaces | list | `[]` | Deprecated: list a `metricsPeers` entry. Namespaces whose every pod may scrape the metrics port, in addition to `metricsPeers`. |
| serviceAccount.create | bool | `true` | Create a ServiceAccount. |
| serviceAccount.annotations | object | `{}` | Annotations on the ServiceAccount. |
| serviceAccount.name | string | `""` | ServiceAccount name (generated when empty). |
| podAnnotations | object | `{}` | Annotations on the pod. |
| podLabels | object | `{}` | Labels on the pod. |
| podSecurityContext | object | `{"fsGroup":1000,"runAsGroup":1000,"runAsNonRoot":true,"runAsUser":1000,"seccompProfile":{"type":"RuntimeDefault"}}` | Pod security context. |
| securityContext | object | `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true,"runAsGroup":1000,"runAsNonRoot":true,"runAsUser":1000,"seccompProfile":{"type":"RuntimeDefault"}}` | Container security context. |
| service.type | string | `"ClusterIP"` | Service type. |
| service.port | int | `8080` | Service port (the container listens on 8080). |
| httpRoute.enabled | bool | `false` | Expose the service through a Gateway API HTTPRoute. |
| httpRoute.parentRefs | list | `[]` | parentRefs of the HTTPRoute (required when enabled). |
| httpRoute.hostnames | list | `[]` | Hostnames matched by the route. |
| httpRoute.annotations | object | `{}` | Annotations on the HTTPRoute. |
| httpRoute.labels | object | `{}` | Labels on the HTTPRoute. |
| resources | object | `{"limits":{"cpu":"500m","ephemeral-storage":"100Mi","memory":"256Mi"},"requests":{"cpu":"50m","ephemeral-storage":"50Mi","memory":"64Mi"}}` | Container resources. |
| observability.otel.endpoint | string | `""` | OTLP collector URL for traces, e.g. `http://otlp-gateway.kube-system.svc:4317` (gRPC) or `https://tempo.example.com:4318` (with protocol `http/protobuf`). Empty exports nothing; inbound `traceparent` headers still propagate. With `networkPolicy.enabled` the policy opens egress to it: the Service's namespace for an in-cluster host, every address otherwise. |
| observability.otel.protocol | string | `"grpc"` | OTLP protocol: `grpc` or `http/protobuf`. |
| observability.otel.headers | string | `""` | OTLP headers (`OTEL_EXPORTER_OTLP_HEADERS`), e.g. `X-Scope-OrgID=giantswarm` for a multi-tenant collector. |
| observability.otel.resourceAttributes | string | `""` | Resource attributes appended to the downward-API `k8s.pod.name`, `k8s.namespace.name` and `k8s.node.name`. |
| observability.otel.sampler | string | `"parentbased_traceidratio"` | `OTEL_TRACES_SAMPLER`. The parent-based default follows the caller's sampling decision and samples `samplerArg` of the traces that start here. |
| observability.otel.samplerArg | string | `"0.1"` | `OTEL_TRACES_SAMPLER_ARG`. |
| observability.metrics.enabled | bool | `true` | Serve Prometheus metrics on `GET /metrics` of the `metrics` port: `mcp_server_operation_duration_seconds` per tool and `http_server_request_duration_seconds` for the MCP endpoint. Off, `OTEL_METRICS_EXPORTER=none`: nothing is served. |
| observability.metrics.port | int | `9464` | Port of the metrics listener, apart from the MCP port so the OAuth guard never covers it. |
| serviceMonitor.enabled | bool | `false` | Render a ServiceMonitor for the `metrics` port. Also needs `observability.metrics.enabled`. |
| serviceMonitor.interval | string | `""` | Scrape interval; empty uses the Prometheus Operator default. |
| serviceMonitor.labels | object | `{"observability.giantswarm.io/tenant":"giantswarm"}` | Labels on the ServiceMonitor, beside the chart's own. The Giant Swarm observability platform routes a scrape to a Mimir tenant by `observability.giantswarm.io/tenant`, which the ServiceMonitor requires. |
| logging.verbose | bool | `false` | Enable debug logging. |
| extraArgs | list | `[]` | Extra container arguments. |
| extraEnv | list | `[]` | Extra environment variables. |
| nodeSelector | object | `{}` | Node selector. |
| tolerations | list | `[]` | Tolerations. |
| affinity | object | `{}` | Affinity. |

## CI values

`ci/ci-values.yaml` holds the values the CI render (`helm template` in app-build-suite) needs beyond the defaults, such as a `required` value without a default.
