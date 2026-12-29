# skill-manager

CIMD is enabled by default. DCR is deprecated by MCP 2026-07-28 and remains a
compatibility fallback; see the [OAuth registration guide](../../docs/oauth-client-registration.md).

Owns the Agent Platform's skill sources, lists their skills and pins skills and plugins to commits, as one MCP server behind muster and a REST API

**Homepage:** <https://github.com/giantswarm/skill-manager>

## Source Code

* <https://github.com/giantswarm/skill-manager>

## Requirements

| Repository | Name | Version |
|------------|------|---------|
| oci://gsoci.azurecr.io/charts/giantswarm | helm-mcp-lib | 0.15.2 |

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| sources | list | `[]` | The skill sources: each the URL of a github.com repository or of a project on a host of `gitHosts`, or `{url, ref, path, readOnly}`. `ref` is a branch, tag or commit (empty: the default branch): what discovery reads and what a skill of the source without its own ref pins. `path` is the directory scanned (empty: the whole repository). `readOnly` is reported, not enforced. A repository given twice needs paths that do not contain each other. |
| gitHosts | list | `[]` | The Git hosts skill sources may live on besides github.com, which `github` configures. Each has a unique `name`, a `type` (`gitlab`: a self-managed GitLab or gitlab.com), its web `url` with port and base path, and the block of its type. Public projects are read without a credential. Internal and private ones, in groups of any depth, are read with each person's own grant of the OAuth application `gitlab.oauth.client`: `id`, and `secretKeyRef` naming its Secret in the release namespace (`key` defaults to `clientSecret`). A person without a grant is asked, with a URL mode elicitation, to sign in to the host at `<oauth issuer>/connect/<name>`. Create the application as confidential, with the scope `read_api` and the redirect URI `<oauth issuer>/connect/<name>/callback`. It needs `oauth.enabled`, `oauth.authorizationServer.enabled` and one replica, and the grants are kept like those of `github.oauth.client`. `caSecretRef` (`key` defaults to `ca.crt`) adds a private CA. A host whose `url` changes to another instance needs a new `name`: a grant belongs to the name. For example `[{name: corp, type: gitlab, url: "https://gitlab.example.com:9443", caSecretRef: {name: corp-ca}, gitlab: {oauth: {client: {id: "0a1b", secretKeyRef: {name: skill-manager-gitlab}}}}}]`. |
| githubOAuth.provider | string | `""` |  |
| githubOAuth.clientID | string | `""` |  |
| githubOAuth.clientSecretRef.name | string | `""` |  |
| githubOAuth.clientSecretRef.key | string | `"clientSecret"` |  |
| github.oauth.client.id | string | `""` |  |
| github.oauth.client.secretKeyRef.name | string | `""` |  |
| github.oauth.client.secretKeyRef.key | string | `"clientSecret"` |  |
| github.oauth.tokenExchange.tokenEndpoint | string | `""` |  |
| github.oauth.tokenExchange.audience | string | `""` | RFC 8693 audience that releases the grant, also the App named in the `grant_required` answer and in the MCPServer's `auth.providerApps`. Required with `tokenEndpoint`. |
| github.oauth.tokenExchange.clientID | string | `""` | Confidential client ID at the broker. Empty: read from the Secret's `client-id` key. |
| github.oauth.tokenExchange.clientSecret | string | `""` | Client secret, rendered into the Secret `<fullname>-github-token-exchange`; prefer `existingSecret`. |
| github.oauth.tokenExchange.existingSecret | string | `""` | Existing Secret in the release namespace with `client-secret` (and `client-id` when `clientID` is empty). |
| github.oauth.tokenExchange.caSecretName | string | `""` | Optional existing Secret with `ca.crt` for the broker's private CA. |
| github.enabled | bool | `false` | Enable private repository access with the legacy `oauthClient` or `tokenExchange` settings. Direct authorization via `githubOAuth` enables private repository access independently. |
| github.apiURL | string | `"https://api.github.com"` | GitHub API base URL: discovery, pinning, the person's access to a private repository. |
| github.apiUrl | string | `""` | Deprecated: use `apiURL`. Honoured only while `apiURL` is left at its default; `apiURL` wins once it is changed. |
| github.tokenExchange.tokenEndpoint | string | `""` | RFC 8693 token endpoint (muster's broker) that releases the person's user token of skill-manager's GitHub App when a private repository needs it; `GET /repos/{owner}/{repo}` as the person then decides. Listings never ask for it: without the grant they leave out the private sources and name `audience` under `grantRequired`; pinning or reading a private skill answers `grant_required`. It exchanges the person's ID token, so it serves callers that forward one; muster's MCPServer names `audience` under `auth.providerApps` only while `muster.mcpServer.auth.forwardToken` is true. Needs `github.enabled` and `oauth.enabled`. Empty: off. |
| github.tokenExchange.audience | string | `""` | RFC 8693 audience that releases the grant, also the App named in the `grant_required` answer and in the MCPServer's `auth.providerApps`. Required with `tokenEndpoint`. |
| github.tokenExchange.clientID | string | `""` | Confidential client ID at the broker. Empty: read from the Secret's `client-id` key. |
| github.tokenExchange.clientSecret | string | `""` | Client secret, rendered into the Secret `<fullname>-github-token-exchange`; prefer `existingSecret`. |
| github.tokenExchange.existingSecret | string | `""` | Existing Secret in the release namespace with `client-secret` (and `client-id` when `clientID` is empty). |
| github.tokenExchange.caSecretName | string | `""` | Optional existing Secret with `ca.crt` for the broker's private CA. |
| github.oauthClient.clientID | string | `""` | Client ID of skill-manager's GitHub App, of which skill-manager is the OAuth client (RFC 6749): it keeps each person's grant of the App, and asks for a missing one with a URL mode elicitation of its connect URL, `<oauth issuer>/connect/github`, where the person signs in as themselves and authorizes the App. Register `<oauth issuer>/connect/github/callback` as the App's callback URL. With `tokenExchange` too, muster's grant is used when skill-manager holds none. The grants are sealed with the OAuth encryption key (`oauth.encryptionKey`) and kept in the OAuth storage (`oauth.storage`): in memory a restart asks again, in Valkey they survive it. `replicaCount` must be 1: a 2025-11-25 MCP session is kept in the pod, bound to its caller, so the URL mode elicitation its initialize declared reaches the call. A call retried after the person accepted the elicitation waits for the grant up to `muster.mcpServer.timeout` less 10 seconds. Needs `github.enabled`, `oauth.enabled` and `oauth.authorizationServer.enabled`. Empty: off. |
| github.oauthClient.existingSecret | string | `""` | Existing Secret in the release namespace with the App's `client-secret`. Required with `clientID`. |
| github.app.secretName | string | `""` | Existing Secret in the release namespace of skill-manager's read-only GitHub App, with the keys `app-id`, `installation-id` and `private-key` (PEM): skills are discovered and pinned with the App's installation tokens, at the App's rate limit. Mutually exclusive with `tokenSecret`. Empty (and no `tokenSecret`): anonymous, public repositories only. |
| github.tokenSecret.name | string | `""` | Deprecated: prefer `app`. Existing Secret in the release namespace with a static GitHub token skills are read with. |
| github.tokenSecret.key | string | `"token"` | Key of the token in that Secret. |
| cacheTTL | string | `"5m"` | How long a source's discovered skills and head commit are reused. A failed read is retried after 30 seconds and keeps the last good listing. |
| oci.registries | list | `["gsoci.azurecr.io","gsociprivate.azurecr.io"]` | The registries (host or host:port) an OCI skill or plugin may come from. No other registry, and none by IP address, is asked; a token realm must be on the registry or another listed host. Empty: no OCI skills. |
| logging.verbose | bool | `false` | Enable debug logging. |
| oauth | object | `{"authorizationServer":{"dynamicClientRegistration":{"enabled":true}},"enabled":false}` | OAuth 2.1 (mcp-oauth), in helm-mcp-lib's `oauth` layout. On, the MCP endpoint and the REST API require a bearer token and every call carries the caller; off, nothing is authenticated and private repositories are refused, only for a server nothing but a trusted proxy can reach. Off by default because it needs the installation's Dex: the `agent-platform` meta chart turns it on. Deployments that accept a forwarded Dex ID token set `resourceServer.requireResourceAccessTokens: false` and name the issuer and accepted audiences in `resourceServer.trustedIssuers`. Dynamic client registration stays on for MCP clients that still register this way. |
| muster | object | `{"mcpServer":{"approval":{"rule":"Allow","tools":{"get_skill":"Allow","get_skill_file":"Allow","list_skill_sources":"Allow","list_skills":"Allow","resolve_skills":"Allow"}},"auth":{"forwardToken":false,"grantScope":"subject"},"description":"Skill sources of this installation, their skills and the pins agents mount them by, for the Agent Platform","displayName":"Skill Manager","enabled":false,"labels":{"agent-platform.giantswarm.io/tool-group":"agent-platform"},"name":"skill-manager","timeout":30}}` | The registration with muster. muster signs in to skill-manager's own authorization server and files the grant under the person (`grantScope: subject`), so it forwards no ID token. |
| networkPolicy | object | `{"egress":[{"ports":[{"port":443,"protocol":"TCP"}],"to":[{"ipBlock":{"cidr":"0.0.0.0/0"}}]}],"enabled":true,"ingress":[{"from":[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"muster"}}},{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"agentgateway"}}},{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"agent-manager"}}}],"ports":[{"port":"http","protocol":"TCP"}]},{"from":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"kube-system"}},"podSelector":{"matchLabels":{"app.kubernetes.io/instance":"alloy-metrics","app.kubernetes.io/name":"alloy"}}}],"ports":[{"port":"metrics","protocol":"TCP"}]}]}` | The NetworkPolicy. Ingress: muster, agentgateway and agent-manager in the release namespace on the `http` port, alloy-metrics on `metrics`. Egress: 443 everywhere, for GitHub, the OCI registries and an external Dex. The chart adds egress to Dex's own port from the OpenID Provider's issuer with `oauth.enabled`, to the hosts of `gitHosts` from their `url`, and to the OTLP collector from `observability.otel.endpoint`: the Service's namespace for an in-cluster `<svc>.<namespace>.svc` host, every address otherwise. |
| podSecurityContext | object | `{"runAsGroup":1000,"runAsUser":1000}` | The pod's security context over helm-mcp-lib's: the image runs as the named user giantswarm, which `runAsNonRoot` checks only by its numeric IDs. |
| securityContext | object | `{"runAsGroup":1000,"runAsUser":1000}` | The container's security context over helm-mcp-lib's, with the same IDs. |

## CI values

`ci/ci-values.yaml` holds the values the CI render (`helm template` in app-build-suite) needs beyond the defaults, such as a `required` value without a default.
