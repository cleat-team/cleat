{{- define "cleat.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "cleat.fullname" -}}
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

{{- define "cleat.labels" -}}
helm.sh/chart: {{ include "cleat.name" . }}-{{ .Chart.Version | replace "+" "_" }}
{{ include "cleat.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "cleat.selectorLabels" -}}
app.kubernetes.io/name: {{ include "cleat.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "cleat.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "cleat.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "cleat.databaseURL" -}}
{{- printf "postgres://%s:%s@%s:%v/%s?sslmode=%s" .Values.postgres.username .Values.postgres.password .Values.postgres.host .Values.postgres.port .Values.postgres.database .Values.postgres.sslmode -}}
{{- end }}

{{- /* The DSN of the migration hook Job (cleat#2117): postgres.* unless migration.username / migration.password name a DDL-capable role. */ -}}
{{- define "cleat.migrationDatabaseURL" -}}
{{- $username := default .Values.postgres.username .Values.migration.username -}}
{{- $password := default .Values.postgres.password .Values.migration.password -}}
{{- printf "postgres://%s:%s@%s:%v/%s?sslmode=%s" $username $password .Values.postgres.host .Values.postgres.port .Values.postgres.database .Values.postgres.sslmode -}}
{{- end }}

{{- /* The worker image reference, the one place it is built (cleat#3762): the Deployment, the migration Job and the upgrade guard all include it, so they cannot name different images.
       An empty image.tag defaults to "v" + the chart's appVersion. The "v" is not decoration: release.yml pushes the image as vX.Y.Z (the VERSION it tags with) and strips the "v" from the chart's
       appVersion, so the bare appVersion names a tag that is never published (measured 404 for cleat-worker:0.8.0 on ghcr.io, 2026-12-26). If the chart is ever packaged with --app-version vX.Y.Z, this renders "vvX.Y.Z". */ -}}
{{- define "cleat.image" -}}
{{- printf "%s:%v" .Values.image.repository (.Values.image.tag | default (printf "v%s" .Chart.AppVersion)) -}}
{{- end }}
