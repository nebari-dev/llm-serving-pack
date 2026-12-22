{{/*
Expand the name of the chart.
*/}}
{{- define "nebari-llm-serving.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "nebari-llm-serving.fullname" -}}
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
Create chart name and version as used by the chart label.
*/}}
{{- define "nebari-llm-serving.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "nebari-llm-serving.labels" -}}
helm.sh/chart: {{ include "nebari-llm-serving.chart" . }}
{{ include "nebari-llm-serving.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "nebari-llm-serving.selectorLabels" -}}
app.kubernetes.io/name: {{ include "nebari-llm-serving.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
The pack's namespace, where the operator and key manager run:
global.namespace, else <release>-nebari-llm-serving-system, or
<release>-system when the release name contains nebari-llm-serving. It reads
only .Release and .Values.global, which every chart in the release sees, so
the bundled OpenMeter subchart calls this same helper. Not derived from
fullnameOverride or nameOverride: those name resources, not the namespace.
*/}}
{{- define "nebari-llm-serving.operatorNamespace" -}}
{{- with (.Values.global).namespace -}}
{{ . }}
{{- else -}}
{{- $full := .Release.Name -}}
{{- if not (contains "nebari-llm-serving" .Release.Name) -}}
{{- $full = printf "%s-nebari-llm-serving" .Release.Name -}}
{{- end -}}
{{- printf "%s-system" ($full | trunc 63 | trimSuffix "-") | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end }}

{{/*
OpenMeter's API: usage.openmeter.url, else the bundled OpenMeter when
openmeter.enabled.
*/}}
{{- define "nebari-llm-serving.openmeterURL" -}}
{{- if .Values.usage.openmeter.url -}}
{{ .Values.usage.openmeter.url }}
{{- else if .Values.openmeter.enabled -}}
{{ printf "http://%s.%s.svc" (include "om.name" (dict "root" . "component" "api")) (include "nebari-llm-serving.openmeterNamespace" .) }}
{{- else -}}
{{ fail "usage.enabled=true needs usage.openmeter.url, or openmeter.enabled=true for the bundled OpenMeter" }}
{{- end -}}
{{- end }}

{{/*
The bundled OpenMeter's namespace: openmeter.namespace, else the pack's.
*/}}
{{- define "nebari-llm-serving.openmeterNamespace" -}}
{{- .Values.openmeter.namespace | default (include "nebari-llm-serving.operatorNamespace" .) -}}
{{- end }}

{{/*
Whether the bundled OpenMeter is in the namespace this chart creates.
Uninstalling deletes that namespace, so keepDataOnUninstall can't keep
anything there (NOTES.txt says so).
*/}}
{{- define "nebari-llm-serving.openmeterInChartNamespace" -}}
{{- if and .Values.openmeter.enabled .Values.createNamespace (eq (include "nebari-llm-serving.openmeterNamespace" .) (include "nebari-llm-serving.operatorNamespace" .)) -}}
true
{{- end -}}
{{- end }}

{{/*
The key-manager's NebariApp name. The nebari-operator names the Secret it
writes for the NebariApp's Keycloak client "<this>-oidc-client", and the
operator Deployment reads issuer-url from that Secret by default.
*/}}
{{- define "nebari-llm-serving.keyManagerNebariAppName" -}}
{{ include "nebari-llm-serving.fullname" . }}-key-manager
{{- end }}

{{/*
The Keycloak client the web app signs people in with: frontend.keycloak.clientId,
else the Nebari operator's name for the NebariApp's SPA client. The app's
config.json, the key-manager's azp pin and the usage API's accepted clients
all take it from here, so they agree.
*/}}
{{- define "nebari-llm-serving.webAppClientID" -}}
{{- .Values.frontend.keycloak.clientId | default (printf "%s-%s-key-manager-spa" (include "nebari-llm-serving.operatorNamespace" .) (include "nebari-llm-serving.fullname" .)) -}}
{{- end }}

{{/*
"true" when the install has the usage API for the web app's usage pages: the
bundled OpenMeter with its console API on, beside the key-manager and the
app. Empty otherwise.

The key-manager passes every signed-in person's request on to that API, and
the API checks who may see everyone's usage. A console in dev mode checks
nothing, so behind a key-manager with sign-in it would show everyone's usage
to anyone who can sign in: the chart refuses that pair. The console ignores
devMode once it has sign-in (om.consoleOIDCEnv), so a leftover devMode is fine
then.
*/}}
{{- define "nebari-llm-serving.usageAPIEnabled" -}}
{{- if and .Values.keyManager.enabled .Values.frontend.enabled .Values.openmeter.enabled ((.Values.openmeter).console).enabled -}}
{{- $signIn := or (((.Values.openmeter).console).oidc).issuerURL ((.Values.openmeter).nebariapp).enabled -}}
{{- if and ((.Values.openmeter).console).devMode (not $signIn) (not .Values.keyManager.devMode.enabled) -}}
{{- fail "openmeter.console.devMode=true needs keyManager.devMode.enabled=true: the key manager passes signed-in people's requests on to the usage API, and a console in dev mode checks no sign-in or groups, so every signed-in person could read everyone's usage. On a dev cluster turn both on; otherwise give the console sign-in (openmeter.nebariapp.enabled or openmeter.console.oidc), or set openmeter.console.enabled=false" -}}
{{- end -}}
true
{{- end -}}
{{- end }}

{{/*
My usage (GET /api/usage/me on the key manager, the web app's My usage page):
on only where OpenMeter's meters carry the subject key, which a person's
spend is read by. limits.enabled already requires that key (see limitsChecks);
without limits, the bundled OpenMeter has it with meters.tagDimensions. An
external OpenMeter without limits is left off: the chart can't see its
meters.
*/}}
{{- define "nebari-llm-serving.bundledTagDimensions" -}}
{{- if and .Values.openmeter.enabled (not .Values.usage.openmeter.url) ((.Values.openmeter).meters).tagDimensions -}}
true
{{- end -}}
{{- end }}

{{- define "nebari-llm-serving.myUsageEnabled" -}}
{{- if and .Values.keyManager.enabled .Values.usage.enabled (or .Values.limits.enabled (include "nebari-llm-serving.bundledTagDimensions" .)) -}}
true
{{- end -}}
{{- end }}

{{/*
The usage API's base URL inside the cluster: the bundled OpenMeter's console
Service.
*/}}
{{- define "nebari-llm-serving.usageAPIURL" -}}
{{ printf "http://%s.%s.svc" (include "om.name" (dict "root" . "component" "console")) (include "nebari-llm-serving.openmeterNamespace" .) }}
{{- end }}

{{/*
The ConfigMap that tells the usage API which clients' tokens to accept
beside its own (key client-ids). The parent chart writes it; the openmeter
subchart's console reads it by this name, which both can work out.
*/}}
{{- define "om.consoleClientsConfigMap" -}}
{{ include "om.name" (dict "root" . "component" "console") }}-clients
{{- end }}

{{/*
The limit checker's name: its Deployment, Service, ServiceAccount, Role,
RoleBinding, PodDisruptionBudget, NetworkPolicy and EnvoyExtensionPolicy,
and its pods' app label.
*/}}
{{- define "nebari-llm-serving.limitCheckerName" -}}
{{ include "nebari-llm-serving.fullname" . }}-limit-checker
{{- end }}

{{/*
What limits.enabled needs (spec Q53), checked at render time:
  - usage.enabled: spend comes from the usage meters, and only with usage
    metering on does the operator remove caller-sent identity headers
    (x-auth-*, x-llm-client-id) on the shared listeners, which the checker
    reads to know who is calling;
  - an OpenMeter (openmeter.enabled or usage.openmeter.url) to read spend from;
  - with the bundled OpenMeter (openmeter.enabled and no usage.openmeter.url),
    openmeter.meters.tagDimensions: spend is read per person by the meters'
    subject groupBy key, which only tagDimensions adds. An external OpenMeter
    (usage.openmeter.url) cannot be checked here: its meters must group by
    subject (docs: Configuration, Spend limits);
  - the key manager: it serves the limits API and the key-owner lookup.
Whether the operator could apply the header removal on the cluster (a
listener-level ClientTrafficPolicy it does not own blocks it) cannot be seen
here: NOTES.txt says how to check.
*/}}
{{- define "nebari-llm-serving.validateLimits" -}}
{{- if .Values.limits.enabled -}}
{{- if not .Values.usage.enabled -}}
{{- fail "limits.enabled=true needs usage.enabled=true: spend comes from the usage meters, and only with usage metering on does the operator remove caller-sent identity headers, which the limit checker relies on" -}}
{{- end -}}
{{- if not (or .Values.openmeter.enabled .Values.usage.openmeter.url) -}}
{{- fail "limits.enabled=true needs an OpenMeter to read spend from: set openmeter.enabled=true for the bundled one, or usage.openmeter.url" -}}
{{- end -}}
{{- if and .Values.openmeter.enabled (not .Values.usage.openmeter.url) (not ((.Values.openmeter).meters).tagDimensions) -}}
{{- fail "limits.enabled=true with the bundled OpenMeter needs openmeter.meters.tagDimensions=true: spend is read per person by the meters' subject groupBy key, which only tagDimensions adds" -}}
{{- end -}}
{{- if not .Values.keyManager.enabled -}}
{{- fail "limits.enabled=true needs keyManager.enabled=true: the key manager serves the limits API and the key-owner lookup the limit checker uses" -}}
{{- end -}}
{{- end -}}
{{- end }}
