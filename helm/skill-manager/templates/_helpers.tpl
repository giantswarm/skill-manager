{{/*
Expand the name of the chart.
*/}}
{{- define "skill-manager.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "skill-manager.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Chart label value. A label value is at most 63 characters and begins and ends
alphanumeric: the cut of a long version (a branch build's
<version>-dev.<branch>.<date>.<time>.<sha>, or the <version>+<digest>
helm-controller installs) can land on any run of ".", "_" (from "+") and "-",
so the whole run is trimmed.
*/}}
{{- define "skill-manager.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimAll "-._" }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "skill-manager.labels" -}}
helm.sh/chart: {{ include "skill-manager.chart" . | quote }}
{{ include "skill-manager.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
application.giantswarm.io/team: {{ index .Chart.Annotations "io.giantswarm.application.team" | quote }}
{{- end }}

{{/*
Selector labels.
*/}}
{{- define "skill-manager.selectorLabels" -}}
app.kubernetes.io/name: {{ include "skill-manager.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end }}

{{/*
ServiceAccount name.
*/}}
{{- define "skill-manager.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "skill-manager.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
The platform identity contract (global.identity), an empty dict when absent.
*/}}
{{- define "skill-manager.globalIdentity" -}}
{{- dig "identity" (dict) (.Values.global | default dict) | toJson }}
{{- end }}

{{/*
Existing Secret with the Dex client secret of the deprecated keys:
oauth.existingSecret, else the platform's global.identity.existingSecret,
else the chart-rendered one.
*/}}
{{- define "skill-manager.oauthSecretName" -}}
{{- $g := include "skill-manager.globalIdentity" . | fromJson -}}
{{- .Values.oauth.existingSecret | default (dig "existingSecret" "" $g) | default (printf "%s-oauth" (include "skill-manager.fullname" .)) }}
{{- end }}

{{/*
Whether the chart renders its own OAuth Secret: the authorization server on,
no authorizationServer.upstream.client.secretKeyRef, no existing Secret named.
*/}}
{{- define "skill-manager.oauthRendersSecret" -}}
{{- $g := include "skill-manager.globalIdentity" . | fromJson -}}
{{- $o := .Values.oauth -}}
{{- if and $o.enabled $o.authorizationServer.enabled (not $o.authorizationServer.upstream.client.secretKeyRef.name) (not $o.existingSecret) (not (dig "existingSecret" "" $g)) }}true{{ end }}
{{- end }}

{{/*
The OAuth settings the Deployment renders, as JSON. Each comes from the
shared layout (oauth.resourceServer, oauth.authorizationServer), else from
the deprecated key it replaces, else from global.identity:
  issuer          authorizationServer.issuer, baseURL, https://<fullname>.<global.domain>
  upstreamIssuer  authorizationServer.upstream.issuer, dex.issuerURL, global.identity.issuerUrl
  clientID        authorizationServer.upstream.client.id, dex.clientID, global.identity.clientId
  clientSecret    authorizationServer.upstream.client.secretKeyRef, existingSecret,
                  global.identity.existingSecret, the chart-rendered Secret
  upstreamCA      authorizationServer.upstream.certificateAuthority.secretKeyRef,
                  dex.caSecret, global.identity.ca
  trustedIssuers  resourceServer.trustedIssuers, else one entry for Dex
                  (openIDProvider), accepting its ID tokens for the union, in
                  this order and without duplicates, of the deprecated
                  trustedAudiences (else clientID) and
                  muster.mcpServer.auth.requiredAudiences: every token muster
                  forwards carries those by construction, so a portal
                  session's ID token is accepted too
A CA is a mount: {volume, secret or configMap, key, dir}; caFile is dir/key.
*/}}
{{- define "skill-manager.oauth" -}}
{{- $o := .Values.oauth -}}
{{- $as := $o.authorizationServer -}}
{{- $up := $as.upstream -}}
{{- $rs := $o.resourceServer -}}
{{- $g := include "skill-manager.globalIdentity" . | fromJson -}}
{{- $domain := dig "domain" "" (.Values.global | default dict) -}}
{{- $derived := "" -}}
{{- if $domain }}{{ $derived = printf "https://%s.%s" (include "skill-manager.fullname" .) $domain }}{{ end -}}
{{- $r := dict "authorizationServer" $as.enabled "mounts" list -}}
{{- $_ := set $r "issuer" (required "oauth.authorizationServer.issuer is required when oauth.enabled (or set global.domain)" ($as.issuer | default $o.baseURL | default $derived)) -}}
{{- $upstreamIssuer := $up.issuer | default $o.dex.issuerURL | default (dig "issuerUrl" "" $g) -}}
{{- $clientID := $up.client.id | default $o.dex.clientID | default (dig "clientId" "" $g) -}}
{{- $_ = set $r "upstreamIssuer" $upstreamIssuer -}}
{{- $_ = set $r "clientID" $clientID -}}
{{- if $up.client.secretKeyRef.name -}}
{{- $_ = set $r "clientSecret" (dict "name" $up.client.secretKeyRef.name "key" (required "oauth.authorizationServer.upstream.client.secretKeyRef.key is required with its name" $up.client.secretKeyRef.key)) -}}
{{- else -}}
{{- $_ = set $r "clientSecret" (dict "name" (include "skill-manager.oauthSecretName" .) "key" "dex-client-secret") -}}
{{- end -}}
{{- $ca := dict -}}
{{- if $up.certificateAuthority.secretKeyRef.name -}}
{{- $ca = dict "secret" $up.certificateAuthority.secretKeyRef.name "key" ($up.certificateAuthority.secretKeyRef.key | default "ca.crt") -}}
{{- else if $o.dex.caSecret.name -}}
{{- $ca = dict "secret" $o.dex.caSecret.name "key" ($o.dex.caSecret.key | default "ca.crt") -}}
{{- else if dig "ca" "secretName" "" $g -}}
{{- $ca = dict "secret" (dig "ca" "secretName" "" $g) "key" (dig "ca" "key" "" $g | default $o.dex.caSecret.key | default "ca.crt") -}}
{{- end -}}
{{- if $ca.secret -}}
{{- $_ = set $ca "volume" "idp-ca" -}}
{{- $_ = set $ca "dir" "/etc/skill-manager/idp-ca" -}}
{{- $_ = set $r "upstreamCA" $ca -}}
{{- $_ = set $r "mounts" (append $r.mounts $ca) -}}
{{- end -}}
{{- $issuers := list -}}
{{- range $i, $entry := $rs.trustedIssuers -}}
{{- $out := omit $entry "certificateAuthority" -}}
{{- with $entry.certificateAuthority -}}
{{- $ca := dict "volume" (printf "trusted-issuer-ca-%d" $i) "dir" (printf "/etc/skill-manager/trusted-issuer-ca/%d" $i) -}}
{{- if .secretKeyRef -}}
{{- $_ := set $ca "secret" (required (printf "oauth.resourceServer.trustedIssuers[%d].certificateAuthority.secretKeyRef.name is required" $i) .secretKeyRef.name) -}}
{{- $_ = set $ca "key" (.secretKeyRef.key | default "ca.crt") -}}
{{- else -}}
{{- $_ := set $ca "configMap" (required (printf "oauth.resourceServer.trustedIssuers[%d].certificateAuthority needs secretKeyRef or configMapKeyRef" $i) (dig "configMapKeyRef" "name" "" .)) -}}
{{- $_ = set $ca "key" (dig "configMapKeyRef" "key" "" . | default "ca.crt") -}}
{{- end -}}
{{- $_ := set $out "caFile" (printf "%s/%s" $ca.dir $ca.key) -}}
{{- $_ = set $r "mounts" (append $r.mounts $ca) -}}
{{- end -}}
{{- $issuers = append $issuers $out -}}
{{- end -}}
{{- if not $issuers -}}
{{- $audiences := list -}}
{{- range concat ($o.trustedAudiences | default (list $clientID)) (.Values.muster.mcpServer.auth.requiredAudiences | default list) -}}
{{- if and . (not (has . $audiences)) }}{{ $audiences = append $audiences . }}{{ end -}}
{{- end -}}
{{- if and $audiences $upstreamIssuer -}}
{{- /* Dex serves its JWKS at <issuer>/keys and signs ID tokens without a typ header. mcp-oauth does not imply the issuer host for private JWKS addresses on a trusted issuer, so it is listed. */ -}}
{{- $entry := dict "issuer" $upstreamIssuer "jwksURI" (printf "%s/keys" (trimSuffix "/" $upstreamIssuer)) "audiences" $audiences "openIDProvider" true "acceptedTypHeaders" (list "" "JWT") -}}
{{- $_ := set $entry "allowPrivateIPJWKSHosts" (concat (list (urlParse $upstreamIssuer).hostname) $o.sso.allowPrivateIPJWKSHosts | uniq) -}}
{{- with $r.upstreamCA }}{{ $_ = set $entry "caFile" (printf "%s/%s" .dir .key) }}{{ end -}}
{{- $issuers = list $entry -}}
{{- end -}}
{{- end -}}
{{- if not $as.enabled -}}
{{- if not $issuers -}}
{{- fail "oauth.authorizationServer.enabled false accepts only trusted issuer tokens: set oauth.resourceServer.trustedIssuers, or the upstream issuer and client ID it is derived from" -}}
{{- end -}}
{{- if not $rs.authorizationServers -}}
{{- fail "oauth.authorizationServer.enabled false needs oauth.resourceServer.authorizationServers: MCP clients discover the authorization server from the protected resource metadata (RFC 9728), and this server then runs none" -}}
{{- end -}}
{{- end -}}
{{- $_ = set $r "trustedIssuers" $issuers -}}
{{- toJson $r -}}
{{- end }}

{{/*
The OTLP collector the pod exports to, as YAML {namespace, port}: the
namespace of an in-cluster Service host (<svc>.<ns>.svc[.cluster.local]),
empty for any other host; the endpoint's port, else the protocol's default
(4317 gRPC, 4318 HTTP). Empty when no endpoint is set.
*/}}
{{- define "skill-manager.otlpEgress" -}}
{{- with .Values.observability.otel.endpoint -}}
{{- $url := urlParse (ternary . (printf "grpc://%s" .) (contains "://" .)) -}}
{{- $hostPort := splitList ":" $url.host -}}
{{- $host := first $hostPort -}}
{{- $port := ternary (last $hostPort) "" (gt (len $hostPort) 1) -}}
{{- if not $port -}}
{{- $port = ternary "4318" "4317" (hasPrefix "http/" ($.Values.observability.otel.protocol | default "grpc")) -}}
{{- end -}}
{{- $labels := splitList "." $host -}}
{{- $namespace := "" -}}
{{- if and (ge (len $labels) 3) (eq (index $labels 2) "svc") -}}
{{- $namespace = index $labels 1 -}}
{{- end -}}
namespace: {{ $namespace | quote }}
port: {{ $port }}
{{- end -}}
{{- end -}}

{{/*
Dex as egress, with oauth.enabled: the issuer's port (else 443 for https, 80
for http) and the namespace of an in-cluster Service host
(<svc>.<ns>.svc[.cluster.local]), empty for any other host. The 443 rule of
networkPolicy.allowInternet does not reach an in-cluster Dex on its own port.
*/}}
{{- define "skill-manager.dexEgress" -}}
{{- if .Values.oauth.enabled -}}
{{- $g := include "skill-manager.globalIdentity" . | fromJson -}}
{{- with (.Values.oauth.authorizationServer.upstream.issuer | default .Values.oauth.dex.issuerURL | default (dig "issuerUrl" "" $g)) -}}
{{- $url := urlParse . -}}
{{- $hostPort := splitList ":" $url.host -}}
{{- $port := ternary (last $hostPort) "" (gt (len $hostPort) 1) -}}
{{- if not $port -}}
{{- $port = ternary "80" "443" (eq $url.scheme "http") -}}
{{- end -}}
{{- $labels := splitList "." (first $hostPort) -}}
{{- $namespace := "" -}}
{{- if and (ge (len $labels) 3) (eq (index $labels 2) "svc") -}}
{{- $namespace = index $labels 1 -}}
{{- end -}}
namespace: {{ $namespace | quote }}
port: {{ $port }}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
"true" when the GitHub token exchange is on: github.enabled and
github.tokenExchange.tokenEndpoint set. Fails on github.enabled without the
token exchange, and on a token exchange the chart cannot run: set while
github.enabled is off, without oauth.enabled, without an audience, or without
a client secret.
*/}}
{{- define "skill-manager.githubTokenExchange" -}}
{{- $exchange := .Values.github.tokenExchange -}}
{{- if and .Values.github.enabled (not $exchange.tokenEndpoint) (not .Values.github.oauthClient.clientID) -}}
{{- fail "github.enabled needs github.oauthClient or github.tokenExchange: private repositories are checked with the person's grant of the GitHub App; set github.oauthClient.clientID and existingSecret, or github.tokenExchange.tokenEndpoint, audience and existingSecret" -}}
{{- end -}}
{{- if $exchange.tokenEndpoint -}}
{{- if not .Values.github.enabled -}}
{{- fail "github.tokenExchange.tokenEndpoint is set while github.enabled is false: set github.enabled to check private repositories as the person" -}}
{{- end -}}
{{- if not .Values.oauth.enabled -}}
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
{{- .Values.github.tokenExchange.existingSecret | default (printf "%s-github-token-exchange" (include "skill-manager.fullname" .)) -}}
{{- end -}}

{{/*
skill-manager's own GitHub grant: "true" when github.oauthClient is set, after
checking what it needs.
*/}}
{{- define "skill-manager.githubOAuthClient" -}}
{{- $client := .Values.github.oauthClient -}}
{{- if $client.clientID -}}
{{- if not .Values.github.enabled -}}
{{- fail "github.oauthClient.clientID is set while github.enabled is false: set github.enabled to check private repositories as the person" -}}
{{- end -}}
{{- if not (and .Values.oauth.enabled .Values.oauth.authorizationServer.enabled) -}}
{{- fail "github.oauthClient keys each grant by the caller's verified identity and proves it in the browser with the authorization server's sign-in: set oauth.enabled and oauth.authorizationServer.enabled" -}}
{{- end -}}
{{- if not $client.existingSecret -}}
{{- fail "github.oauthClient.existingSecret is required with github.oauthClient.clientID" -}}
{{- end -}}
{{- if not .Values.oauth.encryptionKey.secretKeyRef.name -}}
{{- fail "github.oauthClient needs oauth.encryptionKey.secretKeyRef: it seals the grants, the connect flow and the URL elicitations" -}}
{{- end -}}
{{- if ne (int .Values.replicaCount) 1 -}}
{{- fail "github.oauthClient keeps grants in memory: set replicaCount to 1" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}
