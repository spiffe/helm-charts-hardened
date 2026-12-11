{{/*
Expand the name of the chart.
*/}}
{{- define "spire-agent.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "spire-agent.fullname" -}}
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
Allow the release namespace to be overridden for multi-namespace deployments in combined charts
*/}}
{{- define "spire-agent.namespace" -}}
  {{- if .Values.namespaceOverride -}}
    {{- .Values.namespaceOverride -}}
  {{- else if and (dig "spire" "recommendations" "enabled" false .Values.global) (dig "spire" "recommendations" "namespaceLayout" true .Values.global) }}
    {{- if ne (len (dig "spire" "namespaces" "system" "name" "" .Values.global)) 0 }}
      {{- .Values.global.spire.namespaces.system.name }}
    {{- else }}
      {{- printf "spire-system" }}
    {{- end }}
  {{- else -}}
    {{- .Release.Namespace -}}
  {{- end -}}
{{- end -}}

{{- define "spire-agent.server.namespace" -}}
  {{- if .Values.server.namespaceOverride -}}
    {{- .Values.server.namespaceOverride -}}
  {{- else if and (dig "spire" "recommendations" "enabled" false .Values.global) (dig "spire" "recommendations" "namespaceLayout" true .Values.global) }}
    {{- if ne (len (dig "spire" "namespaces" "server" "name" "" .Values.global)) 0 }}
      {{- .Values.global.spire.namespaces.server.name }}
    {{- else }}
      {{- printf "spire-server" }}
    {{- end }}
  {{- else -}}
    {{- .Release.Namespace -}}
  {{- end -}}
{{- end -}}

{{- define "spire-agent.podMonitor.namespace" -}}
  {{- if ne (len .Values.telemetry.prometheus.podMonitor.namespace) 0 }}
    {{- .Values.telemetry.prometheus.podMonitor.namespace }}
  {{- else if ne (len (dig "telemetry" "prometheus" "podMonitor" "namespace" "" .Values.global)) 0 }}
    {{- .Values.global.telemetry.prometheus.podMonitor.namespace }}
  {{- else }}
    {{- include "spire-agent.namespace" . }}
  {{- end }}
{{- end -}}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "spire-agent.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "spire-agent.labels" -}}
helm.sh/chart: {{ include "spire-agent.chart" . | quote }}
{{ include "spire-agent.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "spire-agent.selectorLabels" -}}
app.kubernetes.io/name: {{ include "spire-agent.name" . | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "spire-agent.serviceAccountName" -}}
{{- default (printf "%s-agent" .Release.Name) .Values.serviceAccount.name }}
{{- end }}

{{- define "spire-agent.server-address" }}
{{- if and (ne (len (dig "spire" "upstreamSpireAddress" "" .Values.global)) 0) .Values.upstream }}
{{- print .Values.global.spire.upstreamSpireAddress }}
{{- else if .Values.server.address }}
{{- .Values.server.address }}
{{- else if .Values.server.nameOverride }}
{{ .Release.Name }}-{{ .Values.server.nameOverride }}.{{ include "spire-agent.server.namespace" . }}
{{- else }}
{{ .Release.Name }}-server.{{ include "spire-agent.server.namespace" . }}
{{- end }}
{{- end }}

{{- define "spire-agent.dynamic-registration-address" }}
{{- if and (ne (len (dig "spire" "upstreamDynamicRegistrationAddress" "" .Values.global)) 0) .Values.upstream }}
{{- print .Values.global.spire.upstreamDynamicRegistrationAddress }}
{{- else if .Values.dynamicRegistration.address }}
{{- .Values.dynamicRegistration.address }}
{{- else if .Values.dynamicRegistration.nameOverride }}
{{- .Release.Name }}-{{ .Values.dynamicRegistration.nameOverride }}.{{ include "spire-agent.server.namespace" . }}
{{- else }}
{{- .Release.Name }}-server.{{ include "spire-agent.server.namespace" . }}
{{- end }}
{{- end }}

{{- define "spire-agent.socket-path" -}}
{{- print .Values.socketPath }}
{{- end }}

{{/*
Determine the kubelet address mode (handles backward compatibility)
Returns: auto, localhost, hostname, hostip, or custom
Priority:
1. If kubeletAddress.mode is set to non-default (not auto/empty), use it
2. Else if kubeletConnectByHostname is set, use it (maps to hostname/localhost)
3. Else default to auto
*/}}
{{- define "spire-agent.kubelet-address-mode" -}}
{{-   if and (hasKey .Values "kubeletAddress") (ne .Values.kubeletAddress.mode "") (ne .Values.kubeletAddress.mode "auto") }}
{{-     if not (has .Values.kubeletAddress.mode (list "auto" "localhost" "hostname" "hostip" "custom")) }}
{{-       fail (printf "kubeletAddress.mode must be one of [auto, localhost, hostname, hostip, custom], got: %s" .Values.kubeletAddress.mode) }}
{{-     end }}
{{-     .Values.kubeletAddress.mode }}
{{-   else if ne (.Values.kubeletConnectByHostname | toString) "" }}
{{-     if eq (.Values.kubeletConnectByHostname | toString) "true" }}
{{-       printf "hostname" }}
{{-     else }}
{{-       printf "localhost" }}
{{-     end }}
{{-   else }}
{{-     printf "auto" }}
{{-   end }}
{{- end }}

{{/*
Resolve auto mode to actual mode based on platform
Returns: localhost, hostname, hostip, or custom (never auto)
*/}}
{{- define "spire-agent.kubelet-address-mode-resolved" -}}
{{-   $mode := include "spire-agent.kubelet-address-mode" . }}
{{-   if eq $mode "auto" }}
{{-     if (dig "openshift" false .Values.global) }}
{{-       printf "hostname" }}
{{-     else }}
{{-       printf "localhost" }}
{{-     end }}
{{-   else }}
{{-     $mode }}
{{-   end }}
{{- end }}

{{/*
Whether the agent DaemonSet uses the host network namespace.
hostNetwork true/false wins; auto or empty turns it off when the agent reaches the kubelet by node hostname or IP.
Returns: "true" or "false"
*/}}
{{- define "spire-agent.host-network" -}}
{{-   $resolvedMode := include "spire-agent.kubelet-address-mode-resolved" . }}
{{-   $hostNetwork := not (or (eq $resolvedMode "hostname") (eq $resolvedMode "hostip")) }}
{{-   $hostNetworkValue := .Values.hostNetwork | toString }}
{{-   if and (ne $hostNetworkValue "") (ne $hostNetworkValue "auto") }}
{{-     $hostNetwork = eq $hostNetworkValue "true" }}
{{-   end }}
{{-   $hostNetwork }}
{{- end }}

{{/*
Check if node_name_env should be set in workload attestor config
Returns: "true" if we should set it, empty string otherwise
*/}}
{{- define "spire-agent.should-set-node-name-env" -}}
{{-   $resolvedMode := include "spire-agent.kubelet-address-mode-resolved" . }}
{{-   if or (eq $resolvedMode "hostname") (eq $resolvedMode "hostip") (eq $resolvedMode "custom") }}
{{-     printf "true" }}
{{-   end }}
{{- end }}

{{/*
DEPRECATED: Use spire-agent.kubelet-address-mode-resolved instead
Kept for backward compatibility
*/}}
{{- define "spire-agent.connect-by-hostname" -}}
{{-   $resolvedMode := include "spire-agent.kubelet-address-mode-resolved" . }}
{{-   if or (eq $resolvedMode "hostname") (eq $resolvedMode "hostip") }}
{{-     printf "true" }}
{{-   else }}
{{-     printf "false" }}
{{-   end }}
{{- end }}

{{- define "spire-agent.socket-alternate-names" -}}
{{-   $sockName := .Values.socketPath | base }}
{{-   $l := deepCopy .Values.socketAlternate.names }}
{{-   $l = without $l $sockName }}
names:
{{ $l | toYaml }}
{{- end }}

{{/*
Resolve workloadAttestors.k8s.brokerAPI.accessPolicy to one of the two values
spire itself accepts. "auto" picks permissive only when every enabled broker is
confined to references that cannot name anything off this node, and enforced
otherwise -- including for anything unrecognized, so it fails closed.

The enforced triggers, in order below: a cluster pod reference scope, which lets
a pod reference fall through to the apiserver; an absent or empty
allowedReferenceTypes, which is the case spire treats as "no policy" and leaves
every reference type open over unix; any reference type other than a pid; and
any type reachable over tcp. The types are looked up with dig rather than index
so a broker missing from brokerAPI.brokers resolves to enforced instead of
erroring.
*/}}
{{- define "spire-agent.broker-access-policy" -}}
{{-   $configured := .Values.workloadAttestors.k8s.brokerAPI.accessPolicy | toString }}
{{-   if and (ne $configured "auto") (ne $configured "") }}
{{-     if not (has $configured (list "enforced" "permissive")) }}
{{-       fail (printf "workloadAttestors.k8s.brokerAPI.accessPolicy must be one of [auto, enforced, permissive], got: %s" $configured) }}
{{-     end }}
{{-     $configured }}
{{-   else }}
{{-     $policy := "permissive" }}
{{-     range $key, $value := .Values.workloadAttestors.k8s.brokerAPI.brokers }}
{{-       if or (not (hasKey $value "enabled")) $value.enabled }}
{{-         if eq (dig "podReferenceScope" "" $value | toString) "cluster" }}
{{-           $policy = "enforced" }}
{{-         end }}
{{-         $types := dig $key "allowedReferenceTypes" (list) $.Values.brokerAPI.brokers }}
{{-         if not $types }}
{{-           $policy = "enforced" }}
{{-         end }}
{{-         range $types }}
{{-           if ne (.typeURL | toString) "type.googleapis.com/spiffe.broker.WorkloadPIDReference" }}
{{-             $policy = "enforced" }}
{{-           end }}
{{-           if eq (.allowOverTCP | toString) "true" }}
{{-             $policy = "enforced" }}
{{-           end }}
{{-         end }}
{{-       end }}
{{-     end }}
{{-     $policy }}
{{-   end }}
{{- end }}

{{/*
Prints "true" when prometheus metrics are on. Takes a context with the agent's values.
*/}}
{{- define "spire-agent.prometheus-enabled" }}
{{- if or (dig "telemetry" "prometheus" "enabled" .Values.telemetry.prometheus.enabled .Values.global) (and (dig "spire" "recommendations" "enabled" false .Values.global) (dig "spire" "recommendations" "prometheus" true .Values.global)) }}true{{ end }}
{{- end }}

{{/*
Prints "true" when the agent listens on a port below 1024, which needs NET_BIND_SERVICE. Takes a context with the agent's values.
*/}}
{{- define "spire-agent.binds-low-port" }}
{{- $ports := list .Values.healthChecks.port }}
{{- if eq (.Values.nodeAttestor.httpChallenge.enabled | toString) "true" }}
{{-   $ports = append $ports .Values.nodeAttestor.httpChallenge.port }}
{{- end }}
{{- if include "spire-agent.prometheus-enabled" . }}
{{-   $ports = append $ports .Values.telemetry.prometheus.port }}
{{- end }}
{{- $low := false }}
{{- range $port := $ports }}
{{-   if and (gt (int $port) 0) (lt (int $port) 1024) }}
{{-     $low = true }}
{{-   end }}
{{- end }}
{{- if $low }}true{{ end }}
{{- end }}

{{/*
Prints the capabilities scc.dropAllCapabilities auto and true add back for what the chart knows a container needs, as
YAML with an agent and an fsgroupfix list. Only on OpenShift; false keeps the runtime's default ones.
Takes a context with the agent's values; all agent profiles share the main scc values.
*/}}
{{- define "spire-agent.added-back-capabilities" }}
{{- $agent := list }}
{{- $fsgroupfix := list }}
{{- if and (eq (.Values.global.openshift | toString) "true") (ne (.Values.scc.dropAllCapabilities | toString) "false") }}
{{- /* binding a port below 1024 */}}
{{-   if include "spire-agent.binds-low-port" . }}
{{-     $agent = append $agent "NET_BIND_SERVICE" }}
{{-   end }}
{{- /* the unix attestor reads /proc/<pid>/exe of workloads running as other users to discover their path */}}
{{-   if eq (dig "workloadAttestor" "unix" "plugin_data" "discover_workload_path" false .Values.unsupportedBuiltInPlugins | toString) "true" }}
{{-     $agent = append $agent "SYS_PTRACE" }}
{{-   end }}
{{- /* fsgroupfix runs chown as root */}}
{{-   if gt (int (dig "fsGroup" 0 (include "spire-lib.podsecuritycontext" . | fromYaml))) 0 }}
{{-     $fsgroupfix = append $fsgroupfix "CHOWN" }}
{{-   end }}
{{- end }}
{{- toYaml (dict "agent" $agent "fsgroupfix" $fsgroupfix) }}
{{- end }}

{{/*
The init container that keeps the alternate socket names pointing at the agent socket. Takes a dict with the agent's
Values, and the runAsUser and runAsGroup to run as.
*/}}
{{- define "spire-agent.ensure-alternate-names" -}}
{{- $socketPath := include "spire-agent.socket-path" . -}}
- name: ensure-alternate-names
  image: {{ template "spire-lib.image" (dict "image" .Values.socketAlternate.image "global" .Values.global) }}
  imagePullPolicy: {{ .Values.socketAlternate.image.pullPolicy | quote }}
  command: ["sh", "-xc"]
  {{- /* 1. Look for symlinks pointing at the wrong place and remove them. 2. Make symlinks that don't exist. 3. If new socket is pointing at an existing symlink, remove old symlink. */}}
  args:
    - |
      cd {{ $socketPath | dir }}
      {{- range index (include "spire-agent.socket-alternate-names" . | fromYaml) "names" }}
      L=`readlink {{ . }}`
      [ "x$L" != "x{{ $socketPath | base }}" ] && rm -f {{ . }}
      [ ! -L {{ . }} ] && ln -s {{ $socketPath | base }} {{ . }}
      {{- end }}
      [ -L {{ $socketPath | base }} ] && rm -f {{ $socketPath | base }}
      exit 0
  resources:
    {{- toYaml .Values.resources | nindent 4 }}
  volumeMounts:
    - name: spire-agent-socket-dir
      mountPath: {{ $socketPath | dir }}
  securityContext:
    runAsUser: {{ $.runAsUser }}
    runAsGroup: {{ $.runAsGroup }}
{{- end }}
