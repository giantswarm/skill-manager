{{/*
"true" when the GitHub token exchange is on: github.enabled and
github.tokenExchange.tokenEndpoint set. Fails on github.enabled without the
token exchange or the own grant, and on a token exchange the chart cannot run:
set while github.enabled is off, without oauth.enabled, without an audience,
or without a client secret.
*/}}
{{- define "skill-manager.githubTokenExchange" -}}
{{- $exchange := (include "skill-manager.githubOAuth.exchange" . | fromJson) -}}
{{- if and .Values.github.enabled (not $exchange.tokenEndpoint) (not .Values.github.oauthClient.clientID) (not (include "skill-manager.githubOAuth.direct" . | fromJson).provider) -}}
{{- fail "github.enabled needs github.oauthClient or github.tokenExchange: private repositories are checked with the person's grant of the GitHub App; set github.oauthClient.clientID and existingSecret, or github.tokenExchange.tokenEndpoint, audience and existingSecret" -}}
{{- end -}}
{{- if $exchange.tokenEndpoint -}}
{{- if not (or .Values.github.enabled .Values.github.oauth.tokenExchange.tokenEndpoint) -}}
{{- fail "github.tokenExchange.tokenEndpoint is set while github.enabled is false: set github.enabled to check private repositories as the person" -}}
{{- end -}}
{{- if not (include "helm-mcp-lib.oauth.values" . | fromJson).enabled -}}
{{- fail "github.tokenExchange exchanges the person's ID token, which the server validates as an OAuth resource server: set oauth.enabled" -}}
{{- end -}}
{{- if not $exchange.audience -}}
{{- fail "github.tokenExchange.audience is required with github.tokenExchange.tokenEndpoint" -}}
{{- end -}}
{{- if not (or $exchange.existingSecret $exchange.clientSecret) -}}
{{- fail "github.tokenExchange.existingSecret or github.tokenExchange.clientSecret is required with github.tokenExchange.tokenEndpoint" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}

{{/*
The Secret with the token exchange client: github.tokenExchange.existingSecret,
else the one the chart renders from clientSecret.
*/}}
{{- define "skill-manager.githubTokenExchangeSecretName" -}}
{{- (include "skill-manager.githubOAuth.exchange" . | fromJson).existingSecret | default (printf "%s-github-token-exchange" (include "helm-mcp-lib.fullname" .)) -}}
{{- end -}}

{{/*
skill-manager as the OAuth client of its GitHub App: its client ID when
github.oauthClient.clientID is set,
after checking what it needs. The grants are sealed with the OAuth encryption
key. MCP sessions and pending grant waits require one replica.
*/}}
{{- define "skill-manager.githubOAuthClient" -}}
{{- $client := .Values.github.oauthClient -}}
{{- $shared := (include "skill-manager.githubOAuth.direct" . | fromJson) -}}
{{- if $shared.provider -}}
{{- if or $client.clientID $client.existingSecret -}}
{{- fail "configure only one of githubOAuth and github.oauthClient" -}}
{{- end -}}
{{- if ne $shared.provider "github" -}}
{{- fail "githubOAuth.provider must be github" -}}
{{- end -}}
{{- $client = dict "clientID" (required "githubOAuth.clientID is required" $shared.clientID) "existingSecret" (required "githubOAuth.clientSecretRef.name is required" $shared.clientSecretRef.name) -}}
{{- end -}}
{{- if $client.clientID -}}
{{- if not (or .Values.github.enabled $shared.provider) -}}
{{- fail "github.oauthClient.clientID is set while github.enabled is false: set github.enabled to check private repositories as the person" -}}
{{- end -}}
{{- $oauth := include "helm-mcp-lib.oauth.values" . | fromJson -}}
{{- if not (and $oauth.enabled $oauth.authorizationServer.enabled) -}}
{{- fail "github.oauthClient keys each grant by the caller's verified identity and proves it in the browser with the authorization server's sign-in: set oauth.enabled and oauth.authorizationServer.enabled" -}}
{{- end -}}
{{- if not $client.existingSecret -}}
{{- fail "github.oauthClient.existingSecret is required with github.oauthClient.clientID" -}}
{{- end -}}
{{- if ne (int (include "helm-mcp-lib.workload.values" . | fromJson).replicaCount) 1 -}}
{{- fail "github.oauthClient needs one replica for MCP sessions and pending grants: set replicaCount to 1" -}}
{{- end -}}
{{- $client.clientID -}}
{{- end -}}
{{- end -}}

{{/*
A Git host or repository URL in the form the server compares: lower case,
without the default port and a trailing slash.
*/}}
{{- define "skill-manager.gitURL" -}}
{{- regexReplaceAll "^(https://[^/]+):443(/|$)" (lower . | trimSuffix "/") "${1}${2}" -}}
{{- end -}}

{{/*
gitHosts as the server's --git-hosts, a JSON list with the mounted files in
place of the Secret references. Fails on two hosts of one name or github.com's, a source on no
configured host, and an OAuth client the chart cannot run.
*/}}
{{- define "skill-manager.gitHosts" -}}
{{- $hosts := list -}}
{{- $names := list -}}
{{- $urls := list "https://github.com" -}}
{{- range .Values.gitHosts -}}
{{- if eq .name "github" -}}
{{- fail "gitHosts: the name github is github.com's, which the github values configure" -}}
{{- end -}}
{{- if has .name $names -}}
{{- fail (printf "gitHosts: two hosts are named %q" .name) -}}
{{- end -}}
{{- $names = append $names .name -}}
{{- $urls = append $urls (include "skill-manager.gitURL" .url) -}}
{{- $host := dict "name" .name "type" .type "url" .url -}}
{{- if .caSecretRef -}}
{{- $_ := set $host "caFile" (printf "/etc/skill-manager/git-hosts/%s/ca.crt" .name) -}}
{{- end -}}
{{- with dig "oauth" "client" nil (.gitlab | default dict) -}}
{{- $client := dict "id" .id "secretFile" (printf "/etc/skill-manager/git-hosts/%s/client-secret" $host.name) -}}
{{- $_ := set $host "gitlab" (dict "oauth" (dict "client" $client)) -}}
{{- end -}}
{{- $hosts = append $hosts $host -}}
{{- end -}}
{{- range .Values.sources -}}
{{- $url := kindIs "string" . | ternary . (get (kindIs "map" . | ternary . dict) "url") -}}
{{- $source := include "skill-manager.gitURL" $url -}}
{{- $known := false -}}
{{- range $urls -}}
{{- if hasPrefix (printf "%s/" .) $source -}}
{{- $known = true -}}
{{- end -}}
{{- end -}}
{{- if and (hasPrefix "https://" $source) (not $known) -}}
{{- fail (printf "sources: %s is neither on github.com nor on a host of gitHosts" $url) -}}
{{- end -}}
{{- end -}}
{{- if include "skill-manager.gitHosts.oauthClients" . -}}
{{- $oauth := include "helm-mcp-lib.oauth.values" . | fromJson -}}
{{- if not (and $oauth.enabled $oauth.authorizationServer.enabled) -}}
{{- fail "an OAuth client in gitHosts keys each grant by the caller's verified identity and proves it in the browser with the authorization server's sign-in: set oauth.enabled and oauth.authorizationServer.enabled" -}}
{{- end -}}
{{- if ne (int (include "helm-mcp-lib.workload.values" . | fromJson).replicaCount) 1 -}}
{{- fail "an OAuth client in gitHosts needs one replica for MCP sessions and pending grants: set replicaCount to 1" -}}
{{- end -}}
{{- end -}}
{{- toJson $hosts -}}
{{- end -}}

{{/* "true" when a host of gitHosts has an OAuth client. */}}
{{- define "skill-manager.gitHosts.oauthClients" -}}
{{- $found := "" -}}
{{- range .Values.gitHosts -}}
{{- if dig "oauth" "client" nil (.gitlab | default dict) -}}
{{- $found = "true" -}}
{{- end -}}
{{- end -}}
{{- $found -}}
{{- end -}}

{{/*
The Secrets of gitHosts as the sources of one projected volume, a JSON list:
each host's client secret and CA below its name.
*/}}
{{- define "skill-manager.gitHosts.volumeSources" -}}
{{- $sources := list -}}
{{- range $host := .Values.gitHosts -}}
{{- with dig "oauth" "client" nil (.gitlab | default dict) -}}
{{- $item := dict "key" (.secretKeyRef.key | default "clientSecret") "path" (printf "%s/client-secret" $host.name) -}}
{{- $sources = append $sources (dict "secret" (dict "name" .secretKeyRef.name "items" (list $item))) -}}
{{- end -}}
{{- with .caSecretRef -}}
{{- $item := dict "key" (.key | default "ca.crt") "path" (printf "%s/ca.crt" $host.name) -}}
{{- $sources = append $sources (dict "secret" (dict "name" .name "items" (list $item))) -}}
{{- end -}}
{{- end -}}
{{- toJson $sources -}}
{{- end -}}

{{/*
skill-manager's arguments, as a YAML list. Call with a dict of the root context
as root, the merged oauth, mcp and service values, githubExchange,
githubOAuthClient and gitHosts.
*/}}
{{- define "skill-manager.args" -}}
{{- $root := .root -}}
{{- $values := $root.Values -}}
{{- if .service.mcpPort -}}
{{- fail "skill-manager serves HTTP and MCP on one listener: use service.port" -}}
{{- end -}}
- serve
- --listen=:{{ int .service.port }}
- --mcp-path={{ .mcp.path }}
{{- with $values.sources }}
- {{ printf "--sources=%s" (toJson .) | quote }}
{{- end }}
{{- if $values.gitHosts }}
- {{ printf "--git-hosts=%s" .gitHosts | quote }}
{{- end }}
- --cache-ttl={{ $values.cacheTTL }}
{{- $apiURL := $values.github.apiURL }}
{{- if and $values.github.apiUrl (eq $apiURL "https://api.github.com") }}
{{- $apiURL = $values.github.apiUrl }}
{{- end }}
- --github-api-url={{ $apiURL }}
- --oci-registries={{ join "," $values.oci.registries }}
{{- if $values.github.app.secretName }}
{{- if $values.github.tokenSecret.name }}
{{- fail "github.app.secretName and github.tokenSecret.name are mutually exclusive: skills are read with one credential" }}
{{- end }}
- --github-app-private-key-file=/etc/skill-manager/github-app/private-key
{{- end }}
{{- if .oauth.enabled }}
- --enable-oauth=true
{{- end }}
{{- if .githubExchange }}
{{- with (include "skill-manager.githubOAuth.exchange" $root | fromJson) }}
- --github-token-exchange-endpoint={{ .tokenEndpoint }}
- --github-token-exchange-audience={{ .audience }}
{{- with .clientID }}
- --github-token-exchange-client-id={{ . }}
{{- end }}
- --github-token-exchange-client-id-file=/etc/skill-manager/github-token-exchange/client-id
- --github-token-exchange-client-secret-file=/etc/skill-manager/github-token-exchange/client-secret
{{- if .caSecretName }}
- --github-token-exchange-ca-file=/etc/skill-manager/github-token-exchange-ca/ca.crt
{{- end }}
{{- end }}
{{- end }}
{{- if .githubOAuthClient }}
- --github-oauth-client-id={{ .githubOAuthClient }}
- --github-oauth-client-secret-file=/etc/skill-manager/github-oauth-client/client-secret
{{- end }}
{{- if or .githubOAuthClient (include "skill-manager.gitHosts.oauthClients" $root) }}
{{- /* The retried call's wait ends before muster's call timeout does. */}}
- --github-grant-wait={{ max 0 (sub (int ($values.muster.mcpServer.timeout | default 30)) 10) }}s
{{- end }}
{{- if $values.logging.verbose }}
- --verbose
{{- end }}
{{- end -}}

{{/*
The NetworkPolicy egress rules for the endpoints the server calls, as a JSON
list of helm-mcp-lib.networkPolicy.egressRule: the OpenID Provider's
issuer with oauth.enabled, the hosts of gitHosts, and the OTLP collector of
observability.otel.endpoint (default port 4317 for grpc, 4318 for
http/protobuf).
*/}}
{{- define "skill-manager.networkPolicy.egress" -}}
{{- $rules := list -}}
{{- $oauth := include "helm-mcp-lib.oauth.values" . | fromJson -}}
{{- if $oauth.enabled -}}
{{- $identity := dig "identity" dict (.Values.global | default dict) -}}
{{- with $oauth.authorizationServer.openIDProvider.issuer | default (dig "issuerUrl" "" $identity) -}}
{{- $rules = append $rules (include "helm-mcp-lib.networkPolicy.egressRule" (dict "ctx" $ "url" .) | fromJson) -}}
{{- end -}}
{{- end -}}
{{- range .Values.gitHosts -}}
{{- /* People open the URL in their browser, so gitlab.com is a domain, not the
Service gitlab in the namespace com: the root dot says so to the library. */ -}}
{{- $url := regexReplaceAll "^(https://[^./:]+[.][^./:]+)([:/]|$)" .url "${1}.${2}" -}}
{{- $rules = append $rules (include "helm-mcp-lib.networkPolicy.egressRule" (dict "ctx" $ "url" $url) | fromJson) -}}
{{- end -}}
{{- $otel := include "helm-mcp-lib.otel.values" . | fromJson -}}
{{- with $otel.endpoint -}}
{{- $rules = append $rules (include "helm-mcp-lib.networkPolicy.egressRule" (dict "ctx" $ "url" . "defaultPort" (ternary 4318 4317 (hasPrefix "http/" $otel.protocol))) | fromJson) -}}
{{- end -}}
{{- toJson ($rules | uniq) -}}
{{- end -}}
