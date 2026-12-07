{{- define "platforms.labels" -}}
app.kubernetes.io/name: platforms
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "platforms.image" -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- end -}}

{{- define "platforms.secret" -}}
{{ required "secret.existingSecret is required" .Values.secret.existingSecret }}
{{- end -}}

{{/* One key of the stack's Secret as a variable: (list . "KEY"). */}}
{{- define "platforms.secretEnv" -}}
- name: {{ index . 1 }}
  valueFrom:
    secretKeyRef:
      name: {{ include "platforms.secret" (index . 0) }}
      key: {{ index . 1 }}
{{- end -}}

{{- define "platforms.pullSecrets" -}}
{{- with .Values.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}
