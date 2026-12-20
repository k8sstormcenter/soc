{{- define "soc.chi" -}}
{{- $chi := .Files.Get "files/clickhouse/installation.yaml" -}}
{{- $shipped := "          resources:\n            requests:\n              memory: 2Gi\n              cpu: \"1\"\n            limits:\n              memory: 6Gi\n              cpu: \"3\"\n" -}}
{{- if not (contains $shipped $chi) }}{{ fail "files/clickhouse/installation.yaml no longer has the resources block that clickhouse.resources replaces" }}{{ end -}}
{{- $chi = replace $shipped (printf "          resources:%s\n" (toYaml .Values.clickhouse.resources | nindent 12)) $chi -}}
{{- if not .Values.clickhouse.keeper.enabled -}}
{{- $zk := "    zookeeper:\n      nodes:\n      - host: keeper-forensic-keeper.clickhouse.svc.cluster.local\n        port: 2181\n\n" -}}
{{- if not (contains $zk $chi) }}{{ fail "files/clickhouse/installation.yaml no longer has the zookeeper block that clickhouse.keeper.enabled=false removes" }}{{ end -}}
{{- $chi = replace $zk "" $chi -}}
{{- end -}}
{{ $chi }}
{{- end }}

{{- define "soc.hookImage" -}}
{{ .Values.hooks.image.repository }}:{{ .Values.hooks.image.tag }}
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
