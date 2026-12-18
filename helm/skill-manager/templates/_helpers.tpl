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
skill-manager's arguments, as a YAML list. Call with a dict of the root context
as root, the merged oauth, mcp and service values, githubExchange and
githubOAuthClient.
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
{{- /* The retried call's wait ends before muster's call timeout does. */}}
- --github-grant-wait={{ max 0 (sub (int ($values.muster.mcpServer.timeout | default 30)) 10) }}s
{{- end }}
{{- if $values.logging.verbose }}
- --verbose
{{- end }}
{{- end -}}

{{/*
A URL's host as egress, as JSON {namespace, port}: the namespace of an
in-cluster Service host (<svc>.<ns>.svc[.cluster.local]), empty for any other
host; the URL's port, else defaultPort. Call with dict url and defaultPort.
*/}}
{{- define "skill-manager.urlEgress" -}}
{{- $url := urlParse .url -}}
{{- $hostPort := splitList ":" $url.host -}}
{{- $port := ternary (last $hostPort) (toString .defaultPort) (gt (len $hostPort) 1) -}}
{{- $labels := splitList "." (first $hostPort) -}}
{{- $namespace := "" -}}
{{- if and (ge (len $labels) 3) (eq (index $labels 2) "svc") -}}
{{- $namespace = index $labels 1 -}}
{{- end -}}
{{- toJson (dict "namespace" $namespace "port" (int $port)) -}}
{{- end -}}

{{/*
The egress rules the chart derives from its endpoints, as a JSON list of
NetworkPolicyEgressRules: Dex's port from the OpenID Provider's issuer (else
443 for https, 80 for http) with oauth.enabled, and the OTLP collector's port
from observability.otel.endpoint (else 4317 for grpc, 4318 for http/protobuf).
Each goes to the Service's namespace for an in-cluster host, to every address
otherwise.
*/}}
{{- define "skill-manager.derivedEgress" -}}
{{- $targets := list -}}
{{- $oauth := include "helm-mcp-lib.oauth.values" . | fromJson -}}
{{- if $oauth.enabled -}}
{{- $identity := dig "identity" dict (.Values.global | default dict) -}}
{{- with $oauth.authorizationServer.openIDProvider.issuer | default (dig "issuerUrl" "" $identity) -}}
{{- $targets = append $targets (include "skill-manager.urlEgress" (dict "url" . "defaultPort" (ternary 80 443 (hasPrefix "http://" .))) | fromJson) -}}
{{- end -}}
{{- end -}}
{{- $otel := dig "otel" dict (.Values.observability | default dict) -}}
{{- with $otel.endpoint -}}
{{- $url := ternary . (printf "grpc://%s" .) (contains "://" .) -}}
{{- $targets = append $targets (include "skill-manager.urlEgress" (dict "url" $url "defaultPort" (ternary 4318 4317 (hasPrefix "http/" ($otel.protocol | default "grpc")))) | fromJson) -}}
{{- end -}}
{{- $rules := list -}}
{{- range $targets -}}
{{- $peer := dict "ipBlock" (dict "cidr" "0.0.0.0/0") -}}
{{- if .namespace -}}
{{- $peer = dict "namespaceSelector" (dict "matchLabels" (dict "kubernetes.io/metadata.name" .namespace)) -}}
{{- end -}}
{{- $rules = append $rules (dict "to" (list $peer) "ports" (list (dict "port" (int .port) "protocol" "TCP"))) -}}
{{- end -}}
{{- toJson $rules -}}
{{- end -}}
