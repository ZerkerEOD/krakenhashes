{{/*
Expand the name of the chart.
*/}}
{{- define "krakenhashes-server.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Fully qualified app name.
*/}}
{{- define "krakenhashes-server.fullname" -}}
{{/* Truncate to 55, not 63, so derived resource names (e.g. "-metrics", 8 chars)
     stay within the 63-char Kubernetes name limit and Service DNS/cert SANs match. */}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 55 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 55 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 55 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "krakenhashes-server.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "krakenhashes-server.labels" -}}
helm.sh/chart: {{ include "krakenhashes-server.chart" . }}
{{ include "krakenhashes-server.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: krakenhashes
{{- end }}

{{- define "krakenhashes-server.selectorLabels" -}}
app.kubernetes.io/name: {{ include "krakenhashes-server.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: server
{{- end }}

{{- define "krakenhashes-server.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "krakenhashes-server.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Image reference (tag falls back to chart appVersion).
*/}}
{{- define "krakenhashes-server.image" -}}
{{- $tag := default .Chart.AppVersion .Values.image.tag -}}
{{- printf "%s:%s" .Values.image.repository $tag -}}
{{- end }}

{{/*
Name of the app Secret holding JWT_SECRET / KH_ENCRYPTION_KEY.
*/}}
{{- define "krakenhashes-server.appSecretName" -}}
{{- if .Values.secrets.existingSecret }}
{{- .Values.secrets.existingSecret }}
{{- else }}
{{- printf "%s-app" (include "krakenhashes-server.fullname" .) }}
{{- end }}
{{- end }}

{{/*
Name of the CNPG cluster (and derived app secret / rw service).
*/}}
{{- define "krakenhashes-server.cnpgClusterName" -}}
{{- printf "%s-db" (include "krakenhashes-server.fullname" .) }}
{{- end }}

{{/*
DB password Secret name (external mode).
*/}}
{{- define "krakenhashes-server.dbSecretName" -}}
{{- if .Values.postgresql.external.existingSecret }}
{{- .Values.postgresql.external.existingSecret }}
{{- else }}
{{- printf "%s-db" (include "krakenhashes-server.fullname" .) }}
{{- end }}
{{- end }}
