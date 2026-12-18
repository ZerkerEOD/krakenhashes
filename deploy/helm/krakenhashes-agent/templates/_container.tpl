{{/*
The agent container, shared by the DaemonSet and the ephemeral Deployment.
Call with a dict: {"root": ., "ephemeral": true|false}.
*/}}
{{- define "krakenhashes-agent.agentContainer" -}}
{{- $ := .root -}}
- name: agent
  image: {{ include "krakenhashes-agent.image" $ }}
  imagePullPolicy: {{ $.Values.image.pullPolicy }}
  env:
    {{- include "krakenhashes-agent.env" (dict "root" $ "ephemeral" .ephemeral) | nindent 4 }}
  resources:
    {{- include "krakenhashes-agent.gpuResources" $ | nindent 4 }}
  volumeMounts:
    - name: config
      mountPath: {{ $.Values.paths.configDir }}
    - name: data
      mountPath: {{ $.Values.paths.dataDir }}
    {{- if and (eq $.Values.gpu.vendor "amd") $.Values.gpu.amdMountDevices }}
    - name: kfd
      mountPath: /dev/kfd
    - name: dri
      mountPath: /dev/dri
    {{- end }}
  {{- if and (eq $.Values.gpu.vendor "amd") $.Values.gpu.amdMountDevices }}
  securityContext:
    privileged: true
  {{- else if $.Values.securityContext }}
  securityContext:
    {{- toYaml $.Values.securityContext | nindent 4 }}
  {{- end }}
{{- end }}

{{/*
Volumes for the AMD device mounts + VPN state. Call with root context.
*/}}
{{- define "krakenhashes-agent.extraVolumes" -}}
{{- if and (eq .Values.gpu.vendor "amd") .Values.gpu.amdMountDevices }}
- name: kfd
  hostPath:
    path: /dev/kfd
    type: CharDevice
- name: dri
  hostPath:
    path: /dev/dri
    type: Directory
{{- end }}
{{- if .Values.vpn.enabled }}
- name: vpn-state
  emptyDir: {}
{{- end }}
{{- end }}
