{{/*
VPN sidecar container (userspace, exposes a local SOCKS5 proxy the agent dials
through). Call with the root context. Provider-specific defaults are applied for
tailscale; netbird/wireguard receive the auth key env and run the supplied image.
*/}}
{{- define "krakenhashes-agent.vpnSidecar" -}}
- name: vpn
  image: {{ required "vpn.sidecarImage is required when vpn.enabled" .Values.vpn.sidecarImage }}
  imagePullPolicy: {{ .Values.image.pullPolicy }}
  env:
    {{- if .Values.vpn.authKeySecret }}
    - name: KH_VPN_AUTHKEY
      valueFrom:
        secretKeyRef:
          name: {{ .Values.vpn.authKeySecret }}
          key: {{ .Values.vpn.authKeySecretKey }}
    {{- end }}
    {{- if eq .Values.vpn.provider "tailscale" }}
    - name: TS_AUTHKEY
      valueFrom:
        secretKeyRef:
          name: {{ required "vpn.authKeySecret is required for tailscale" .Values.vpn.authKeySecret }}
          key: {{ .Values.vpn.authKeySecretKey }}
    - name: TS_USERSPACE
      value: "true"
    - name: TS_SOCKS5_SERVER
      value: "localhost:1055"
    - name: TS_OUTBOUND_HTTP_PROXY_LISTEN
      value: "localhost:1055"
    - name: TS_STATE_DIR
      value: "/tmp/tailscale"
    {{- end }}
  securityContext:
    runAsUser: 0
  volumeMounts:
    - name: vpn-state
      mountPath: /tmp/tailscale
{{- end }}
