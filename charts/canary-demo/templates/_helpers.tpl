{{/*
Chart name, truncated to the 63-character DNS label limit.
*/}}
{{- define "canary-demo.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Fully qualified app name. If the release name already contains the chart
name it is not repeated.
*/}}
{{- define "canary-demo.fullname" -}}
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

{{- define "canary-demo.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
The image tag; falls back to the chart appVersion.
*/}}
{{- define "canary-demo.imageTag" -}}
{{- .Values.image.tag | default .Chart.AppVersion }}
{{- end }}

{{- define "canary-demo.selectorLabels" -}}
app.kubernetes.io/name: {{ include "canary-demo.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "canary-demo.labels" -}}
helm.sh/chart: {{ include "canary-demo.chart" . }}
{{ include "canary-demo.selectorLabels" . }}
app.kubernetes.io/version: {{ include "canary-demo.imageTag" . | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "canary-demo.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "canary-demo.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "canary-demo.analysisTemplateName" -}}
{{- printf "%s-canary-health" (include "canary-demo.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
PromQL label selector for the canary pods' request metrics. The
rollouts_pod_template_hash label is copied from the pod by the
ServiceMonitor relabeling; the args.canary-hash placeholder is filled in by
Argo Rollouts when it creates the AnalysisRun.
*/}}
{{- define "canary-demo.canarySelector" -}}
namespace="{{ .Release.Namespace }}", service="{{ include "canary-demo.fullname" . }}", handler="root", rollouts_pod_template_hash="{{ "{{args.canary-hash}}" }}"
{{- end }}
