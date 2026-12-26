{{/*
The agent container, shared by the DaemonSet and the ephemeral Deployment.
Call with a dict: {"root": ., "ephemeral": true|false}.
*/}}
{{- define "krakenhashes-agent.agentContainer" -}}
{{- $ := .root -}}
- name: agent
  image: {{ include "krakenhashes-agent.image" $ }}
  imagePullPolicy: {{ $.Values.image.pullPolicy }}
  {{- if not .ephemeral }}
  # Stable (non-ephemeral) agents are configured by FLAGS, not the process
  # environment. By design the agent reads the environment only in ephemeral
  # mode; otherwise it reads a .env file, which a pod has none of. Flags are the
  # highest-precedence source and work in every mode. kubelet resolves $(VAR)
  # from the env below, so the claim code still comes from the Secret and never
  # appears in the pod spec. (The ephemeral pool sets KH_EPHEMERAL=true and is
  # env-driven, so it needs no args.)
  args:
    - --host
    - $(KH_HOST):$(KH_PORT)
    - --claim
    - $(KH_CLAIM_CODE)
    - --config-dir
    - $(KH_CONFIG_DIR)
    - --data-dir
    - $(KH_DATA_DIR)
    {{- if not $.Values.backend.useTLS }}
    - --tls=false
    {{- end }}
    {{- with $.Values.extraArgs }}
    {{- toYaml . | nindent 4 }}
    {{- end }}
  {{- else if $.Values.extraArgs }}
  args:
    {{- toYaml $.Values.extraArgs | nindent 4 }}
  {{- end }}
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
  # Direct /dev/kfd + /dev/dri access needs a privileged container. Merge
  # privileged:true WITH the configured securityContext so runAsUser/runAsGroup
  # (and anything else set) are preserved: otherwise this container would run as
  # the image's default uid while the fix-permissions init container chowns the
  # mounts to the configured uid, and the agent could not write to them.
  securityContext:
    {{- toYaml (merge (dict "privileged" true) (deepCopy $.Values.securityContext)) | nindent 4 }}
  {{- else if $.Values.securityContext }}
  securityContext:
    {{- toYaml $.Values.securityContext | nindent 4 }}
  {{- end }}
{{- end }}

{{/*
Init container that makes the mounted config/data dirs writable by the agent.
The image runs as uid 1000 (user "krakenhashes"), but hostPath and emptyDir
mounts are created root-owned, so without this the agent cannot create its
binaries/wordlists/cert dirs. Call with root context. Returns the container item.
*/}}
{{- define "krakenhashes-agent.initContainers" -}}
{{- $uid := .Values.securityContext.runAsUser | default .Values.podSecurityContext.runAsUser | default 1000 -}}
{{- $gid := .Values.securityContext.runAsGroup | default .Values.podSecurityContext.runAsGroup | default .Values.podSecurityContext.fsGroup | default 1000 -}}
- name: fix-permissions
  image: {{ include "krakenhashes-agent.image" . }}
  imagePullPolicy: {{ .Values.image.pullPolicy }}
  command:
    - sh
    - -c
    - chown -R {{ $uid }}:{{ $gid }} {{ .Values.paths.configDir }} {{ .Values.paths.dataDir }}
  securityContext:
    runAsUser: 0
  volumeMounts:
    - name: config
      mountPath: {{ .Values.paths.configDir }}
    - name: data
      mountPath: {{ .Values.paths.dataDir }}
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
