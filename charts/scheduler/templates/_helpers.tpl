{{/*
Expand the name of the chart.
*/}}
{{- define "nova-scheduler.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "nova-scheduler.fullname" -}}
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
{{- define "nova-scheduler.labels" -}}
app.kubernetes.io/name: {{ include "nova-scheduler.name" . }}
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
{{- define "nova-scheduler.selectorLabels" -}}
app.kubernetes.io/name: {{ include "nova-scheduler.name" . }}
app.kubernetes.io/part-of: elotl-nova
{{- end }}

{{/*
The workloadAwareScheduling values if enabled, plus apiserverTag and controllerManagerTag: the image tag of each
component, raised to minKubernetesVersion if older, so enabling the feature never downgrades the control plane.
An empty dict if disabled. Fails if minKubernetesVersion is older than v1.37, where the Workload and PodGroup APIs
are not beta, or if a version is not of the form v1.37.0.
*/}}
{{- define "nova-scheduler.workloadAwareScheduling" -}}
{{- $was := .Values.scheduler.workloadAwareScheduling | default dict -}}
{{- if $was.enabled -}}
{{- $versionPattern := "^v?[0-9]+\\.[0-9]+\\.[0-9]+" -}}
{{- $min := toString $was.minKubernetesVersion -}}
{{- if not (regexMatch $versionPattern $min) -}}
{{- fail (printf "scheduler.workloadAwareScheduling.minKubernetesVersion must be a Kubernetes version such as \"v1.37.0\", got %q" $min) -}}
{{- end -}}
{{- if not (semverCompare ">=1.37.0-0" $min) -}}
{{- fail (printf "scheduler.workloadAwareScheduling.minKubernetesVersion must be v1.37.0 or later, got %q" $min) -}}
{{- end -}}
{{- $tags := dict -}}
{{- range $key, $tag := dict "apiserverTag" .Values.apiserver.image.tag "controllerManagerTag" .Values.controllerManager.image.tag -}}
{{- $tag = toString $tag -}}
{{- if not (regexMatch $versionPattern $tag) -}}
{{- fail (printf "with scheduler.workloadAwareScheduling enabled, the kube-apiserver and kube-controller-manager image tags must be Kubernetes versions such as \"v1.37.0\", got %q" $tag) -}}
{{- end -}}
{{- if lt ((semver $tag).Compare (semver $min)) 0 -}}
{{- $tag = $min -}}
{{- end -}}
{{- $_ := set $tags $key $tag -}}
{{- end -}}
{{- merge $tags $was | toJson -}}
{{- else -}}
{{- toJson dict -}}
{{- end -}}
{{- end }}

{{/*
Docker config JSON for image pull secret
*/}}
{{- define "nova-scheduler.dockerConfigJSON" -}}
{{- $config := dict "auths" (dict .Values.imagePullSecret.registry (dict "username" .Values.imagePullSecret.username "password" .Values.imagePullSecret.password)) -}}
{{- $config | toJson | b64enc -}}
{{- end }}