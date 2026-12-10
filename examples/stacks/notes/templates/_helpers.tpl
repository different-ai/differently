{{- define "notes.name" -}}
{{- .Release.Name | trunc 50 | trimSuffix "-" -}}
{{- end -}}

{{- define "notes.secret" -}}
{{- .Values.secret.existingSecret | default (printf "%s-secret" (include "notes.name" .)) -}}
{{- end -}}

{{- define "notes.labels" -}}
app.kubernetes.io/name: notes
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end -}}

{{- define "notes.image" -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- end -}}

{{/* The three secret values, each read from the Secret by name. */}}
{{- define "notes.secretEnv" -}}
{{- range $key := list "DATABASE_URL" "SESSION_SECRET" "ENCRYPTION_KEY" }}
- name: {{ $key }}
  valueFrom:
    secretKeyRef:
      name: {{ include "notes.secret" $ }}
      key: {{ $key }}
{{- end }}
{{- end -}}
