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
{{ .Values.image.registry }}/{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end }}

{{- define "opengent-operator.registrationSecret" -}}
{{- .Values.registration.existingSecret | default "opengent-operator-registration" }}
{{- end }}
