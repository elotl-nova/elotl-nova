{{/*
Expand the name of the chart.
*/}}
{{- define "nova-agent.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "nova-agent.fullname" -}}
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
Common labels
*/}}
{{- define "nova-agent.labels" -}}
app.kubernetes.io/name: nova-agent
app.kubernetes.io/part-of: elotl-nova
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "nova-agent.selectorLabels" -}}
app.kubernetes.io/name: nova-agent
app.kubernetes.io/part-of: elotl-nova
{{- end }}

{{/*
Image reference
*/}}
{{- define "nova-agent.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end }}

{{/*
Docker config JSON for image pull secret
*/}}
{{- define "nova-agent.dockerConfigJSON" -}}
{{- $config := dict "auths" (dict .Values.imagePullSecrets.registry (dict "username" .Values.imagePullSecrets.username "password" .Values.imagePullSecrets.password)) -}}
{{- $config | toJson | b64enc -}}
{{- end }}

{{/*
Sanitized cluster name: replace underscores with dashes
*/}}
{{- define "nova-agent.clusterName" -}}
{{- required "clusterName is required" .Values.clusterName | replace "_" "-" }}
{{- end }}