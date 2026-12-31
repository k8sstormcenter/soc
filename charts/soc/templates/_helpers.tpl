{{- define "soc.chi" -}}
{{- $chi := .Files.Get "files/clickhouse/installation.yaml" -}}
{{- $shipped := "          resources:\n            requests:\n              memory: 512Mi\n              cpu: 250m\n            limits:\n              memory: 3Gi\n              cpu: \"1\"\n" -}}
{{- if not (contains $shipped $chi) }}{{ fail "files/clickhouse/installation.yaml no longer has the resources block that clickhouse.resources replaces" }}{{ end -}}
{{ replace $shipped (printf "          resources:%s\n" (toYaml .Values.clickhouse.resources | nindent 12)) $chi }}
{{- end }}

{{- define "soc.hookImage" -}}
{{ include "soc.image" .Values.hooks.image }}
{{- end }}

{{- define "soc.image" -}}
{{ .repository }}:{{ .tag }}{{ if .digest }}@{{ .digest }}{{ end }}
{{- end }}

{{- define "soc.hookAnnotations" -}}
helm.sh/hook: pre-install,pre-upgrade,post-install,post-upgrade
helm.sh/hook-delete-policy: before-hook-creation,hook-succeeded
{{- end }}

{{- define "soc.setupNamespaces" -}}
{{- $ns := dict -}}
{{- if .Values.clickhouse.enabled }}{{ $_ := set $ns "clickhouse" true }}{{ $_ := set $ns "pl" true }}{{ $_ := set $ns "honey" true }}{{ end -}}
{{- if .Values.aedx.enabled }}{{ $_ := set $ns "pl" true }}{{ $_ := set $ns "honey" true }}{{ end -}}
{{- $consumer := (index .Values "bob-daemon" "nodeAgent" "directAlerts" "consumerNamespace") | default "" -}}
{{- if and .Values.kubescape.enabled $consumer }}{{ $_ := set $ns $consumer true }}{{ end -}}
{{ keys $ns | sortAlpha | join " " }}
{{- end }}

{{- define "soc.podSecurity" -}}
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  runAsNonRoot: true
  runAsUser: 1001
  capabilities:
    drop: ["ALL"]
  seccompProfile:
    type: RuntimeDefault
{{- end }}

{{- define "soc.clickhouseHost" -}}
{{- if .Values.clickhouse.host -}}
{{ .Values.clickhouse.host }}
{{- else -}}
clickhouse-forensic-soc-db.clickhouse.svc.{{ .Values.clusterDomain | default "cluster.local" }}
{{- end -}}
{{- end }}

{{- define "soc.calibrator.enabled" -}}
{{- $enabled := false -}}
{{- if .Values.aedx.enabled -}}
  {{- if and (hasKey .Values "calibrator") (kindIs "map" .Values.calibrator) (hasKey .Values.calibrator "enabled") -}}
    {{- $enabled = .Values.calibrator.enabled -}}
  {{- else if and (hasKey .Values.aedx "calibrator") (kindIs "map" .Values.aedx.calibrator) (hasKey .Values.aedx.calibrator "enabled") -}}
    {{- $enabled = .Values.aedx.calibrator.enabled -}}
  {{- end -}}
{{- end -}}
{{- $tag := toString (.Values.aedx.dxDaemon.image.tag | default "") -}}
{{- range (list "-justice" "-active" "-intelligence" "-heroic" "-gregorian" "-fury" "-echo" "-deodorant" "-citadel" "-bastion" "-anvil") -}}
  {{- if contains . $tag -}}
    {{- $enabled = false -}}
  {{- end -}}
{{- end -}}
{{- if $enabled }}true{{- end -}}
{{- end }}
