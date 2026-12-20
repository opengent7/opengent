{{- define "opengent-operator.name" -}}opengent-operator{{- end }}

{{- define "opengent-operator.labels" -}}
app.kubernetes.io/name: opengent-operator
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end }}

{{- define "opengent-operator.selector" -}}
app.kubernetes.io/name: opengent-operator
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "opengent-operator.image" -}}
{{- if .Values.image.digest -}}
{{ .Values.image.registry }}/{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.registry }}/{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}
{{- end }}

{{- define "opengent-operator.egressImage" -}}
{{- if .Values.egress.digest -}}
{{ .Values.image.registry }}/{{ .Values.egress.repository }}@{{ .Values.egress.digest }}
{{- else -}}
{{ .Values.image.registry }}/{{ .Values.egress.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}
{{- end }}

{{- define "opengent-operator.registrationSecret" -}}
{{- $reg := .Values.registration | default dict }}
{{- $reg.existingSecret | default "opengent-operator-registration" }}
{{- end }}
