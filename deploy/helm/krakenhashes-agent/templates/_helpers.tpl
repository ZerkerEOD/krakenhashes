{{- define "krakenhashes-agent.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "krakenhashes-agent.fullname" -}}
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

{{- define "krakenhashes-agent.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "krakenhashes-agent.labels" -}}
helm.sh/chart: {{ include "krakenhashes-agent.chart" . }}
{{ include "krakenhashes-agent.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: krakenhashes
{{- end }}

{{- define "krakenhashes-agent.selectorLabels" -}}
app.kubernetes.io/name: {{ include "krakenhashes-agent.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: agent
{{- end }}

{{- define "krakenhashes-agent.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "krakenhashes-agent.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "krakenhashes-agent.image" -}}
{{- $tag := default .Chart.AppVersion .Values.image.tag -}}
{{- printf "%s:%s" .Values.image.repository $tag -}}
{{- end }}

{{- define "krakenhashes-agent.enrollmentSecretName" -}}
{{- if .Values.enrollment.existingSecret }}
{{- .Values.enrollment.existingSecret }}
{{- else }}
{{- printf "%s-enrollment" (include "krakenhashes-agent.fullname" .) }}
{{- end }}
{{- end }}

{{- define "krakenhashes-agent.gpuResourceName" -}}
{{- if .Values.gpu.resourceName }}
{{- .Values.gpu.resourceName }}
{{- else if eq .Values.gpu.vendor "amd" }}
{{- "amd.com/gpu" }}
{{- else }}
{{- "nvidia.com/gpu" }}
{{- end }}
{{- end }}

{{/*
Agent container env. Call with a dict: {"root": ., "ephemeral": true|false}.
*/}}
{{- define "krakenhashes-agent.env" -}}
{{- $ := .root -}}
- name: KH_HOST
  value: {{ required "backend.host is required" $.Values.backend.host | quote }}
- name: KH_PORT
  value: {{ $.Values.backend.port | quote }}
- name: KH_HTTP_PORT
  value: {{ $.Values.backend.httpPort | quote }}
- name: USE_TLS
  value: {{ $.Values.backend.useTLS | quote }}
- name: KH_CONFIG_DIR
  value: {{ $.Values.paths.configDir | quote }}
- name: KH_DATA_DIR
  value: {{ $.Values.paths.dataDir | quote }}
- name: KH_CLAIM_CODE
  valueFrom:
    secretKeyRef:
      name: {{ include "krakenhashes-agent.enrollmentSecretName" $ }}
      key: KH_CLAIM_CODE
{{- if .ephemeral }}
- name: KH_EPHEMERAL
  value: "true"
{{- end }}
{{- if eq $.Values.gpu.vendor "nvidia" }}
- name: NVIDIA_VISIBLE_DEVICES
  value: "all"
- name: NVIDIA_DRIVER_CAPABILITIES
  value: "compute,utility"
{{- end }}
{{- if $.Values.vpn.enabled }}
- name: ALL_PROXY
  value: {{ $.Values.vpn.socksProxy | quote }}
- name: HTTP_PROXY
  value: {{ $.Values.vpn.socksProxy | quote }}
- name: HTTPS_PROXY
  value: {{ $.Values.vpn.socksProxy | quote }}
- name: all_proxy
  value: {{ $.Values.vpn.socksProxy | quote }}
- name: http_proxy
  value: {{ $.Values.vpn.socksProxy | quote }}
- name: https_proxy
  value: {{ $.Values.vpn.socksProxy | quote }}
{{- with $.Values.vpn.extraEnv }}
{{- toYaml . | nindent 0 }}
{{- end }}
{{- end }}
{{- with $.Values.extraEnv }}
{{- toYaml . | nindent 0 }}
{{- end }}
{{- end }}

{{/*
GPU resource limits block. Call with root context.
*/}}
{{- define "krakenhashes-agent.gpuResources" -}}
{{- $base := default dict .Values.resources -}}
{{- $res := deepCopy $base -}}
{{- $limits := default dict $res.limits -}}
{{- $_ := set $limits (include "krakenhashes-agent.gpuResourceName" .) .Values.gpu.count -}}
{{- $_ := set $res "limits" $limits -}}
{{- toYaml $res -}}
{{- end }}
