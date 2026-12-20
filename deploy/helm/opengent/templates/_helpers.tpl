{{- define "opengent.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}{{ .Release.Name | trunc 63 | trimSuffix "-" }}{{- else -}}{{ printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" }}{{- end -}}
{{- end -}}

{{- define "opengent.labels" -}}
app.kubernetes.io/name: opengent
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "opengent.selector" -}}
app.kubernetes.io/name: opengent
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "opengent.image" -}}
{{ .root.Values.image.registry }}/{{ .name }}:{{ .root.Values.image.tag | default .root.Chart.AppVersion }}
{{- end -}}

{{- define "opengent.secretName" -}}
{{ .Values.secrets.existingSecret | default (printf "%s-secrets" (include "opengent.fullname" .)) }}
{{- end -}}

{{- define "opengent.caSecretName" -}}
{{ .Values.ca.existingSecret | default (printf "%s-ca" (include "opengent.fullname" .)) }}
{{- end -}}

{{/* 数据库连接串的来源：始终经 Secret 挂载（existingSecret 的 database-url，或本 Chart 管理的 Secret），绝不以明文 value 注入 PodSpec。 */}}
{{- define "opengent.databaseURLEnv" -}}
{{- if and .Values.database.url .Values.secrets.existingSecret }}
{{- fail "database.url must not be set alongside secrets.existingSecret (store the connection string in the existingSecret key 'database-url' instead of plaintext PodSpec env)" }}
{{- end }}
- name: OPENGENT_DATABASE__URL
  valueFrom:
    secretKeyRef:
      name: {{ include "opengent.secretName" . }}
      key: database-url
{{- end -}}

{{- define "opengent.objectstoreSecretName" -}}
{{ .Values.objectstore.existingSecret | default (printf "%s-objectstore" (include "opengent.fullname" .)) }}
{{- end -}}

{{/* server 与 gateway 共用的环境变量。 */}}
{{- define "opengent.platformEnv" -}}
- name: OPENGENT_MODE
  value: {{ .Values.mode | quote }}
- name: OPENGENT_LOG__FORMAT
  value: json
{{ include "opengent.databaseURLEnv" . }}
- name: OPENGENT_DATABASE__MAX_CONNS
  value: {{ .Values.database.maxConns | quote }}
- name: OPENGENT_AUTH__SIGNING_KEY
  valueFrom:
    secretKeyRef:
      name: {{ include "opengent.secretName" . }}
      key: signing-key
- name: OPENGENT_SECRETS__MASTER_KEY
  valueFrom:
    secretKeyRef:
      name: {{ include "opengent.secretName" . }}
      key: master-key
{{- if .Values.secrets.legacyAADWrite }}
- name: OPENGENT_SECRETS__LEGACY_AAD_WRITE
  value: "true"
{{- end }}
- name: OPENGENT_TUNNEL__CA_CERT_FILE
  value: /etc/opengent/ca/ca.pem
- name: OPENGENT_TUNNEL__CA_KEY_FILE
  value: /etc/opengent/ca/ca-key.pem
- name: OPENGENT_TUNNEL__SERVER_NAME
  value: {{ .Values.tunnel.serverName | quote }}
- name: OPENGENT_HTTP__PUBLIC_URL
  value: {{ .Values.publicURL | quote }}
- name: OPENGENT_HTTP__ENV_DOMAIN
  value: {{ .Values.envDomain | quote }}
- name: OPENGENT_HTTP__ENV_SCHEME
  value: {{ .Values.envScheme | quote }}
- name: OPENGENT_HTTP__PREVIEW_DOMAIN
  value: {{ .Values.previewDomain | default "" | quote }}
{{- end -}}

{{/* 等待数据库：server 等到可以连接，gateway 等到迁移创建应用角色并达到最低所需迁移版本（避免已有库升级时抢跑新列查询）。 */}}
{{- define "opengent.waitForDatabase" -}}
{{- $requiredMigration := "" -}}
{{- if eq .mode "role" -}}
{{- if kindIs "invalid" .root.Values.database.requiredMigrationVersion -}}
{{- $requiredMigration = trim (.root.Files.Get "files/required-migration-version") -}}
{{- else -}}
{{- $requiredMigration = trim (toString .root.Values.database.requiredMigrationVersion) -}}
{{- if eq $requiredMigration "" -}}
{{- $requiredMigration = trim (.root.Files.Get "files/required-migration-version") -}}
{{- end -}}
{{- end -}}
{{- if and (ne $requiredMigration "") (not (regexMatch "^[0-9]+$" $requiredMigration)) -}}
{{- fail (printf "database.requiredMigrationVersion must be a numeric goose migration version (or \"0\"), got %q" $requiredMigration) -}}
{{- end -}}
{{- end -}}
- name: wait-for-database
  image: {{ .root.Values.postgresql.image }}
  command: ["sh", "-c"]
  args:
    - |
      {{- if eq .mode "role" }}
      {{- if and (ne $requiredMigration "") (ne $requiredMigration "0") }}
      until psql "$OPENGENT_DATABASE__URL" -tAc "SELECT 1 FROM pg_roles WHERE rolname = 'opengent_app' AND coalesce((SELECT max(version_id) FROM (SELECT DISTINCT ON (version_id) version_id, is_applied FROM goose_db_version ORDER BY version_id, id DESC) latest WHERE is_applied), 0) >= {{ $requiredMigration }}" 2>/dev/null | grep -q 1; do echo "waiting for migrations (>= {{ $requiredMigration }})"; sleep 2; done
      {{- else }}
      until psql "$OPENGENT_DATABASE__URL" -tAc "SELECT 1 FROM pg_roles WHERE rolname = 'opengent_app'" 2>/dev/null | grep -q 1; do echo "waiting for migrations"; sleep 2; done
      {{- end }}
      {{- else }}
      until pg_isready -q -d "$OPENGENT_DATABASE__URL"; do echo "waiting for the database"; sleep 2; done
      {{- end }}
  env:
    {{- include "opengent.databaseURLEnv" .root | nindent 4 }}
  securityContext:
    runAsUser: 70
    allowPrivilegeEscalation: false
    readOnlyRootFilesystem: true
    capabilities:
      drop: ["ALL"]
{{- end -}}

{{- /* Redis 是否配置（外部地址、已有 Secret 或自带的 Valkey）。 */}}
{{- define "opengent.redisEnabled" -}}
{{- if or .Values.redis.url .Values.redis.existingSecret .Values.redis.bundled.enabled }}true{{ end }}
{{- end -}}

{{- define "opengent.redisSecretName" -}}
{{- .Values.redis.existingSecret | default (printf "%s-redis" (include "opengent.fullname" .)) }}
{{- end -}}

{{/* 对象存储环境变量（控制面用于快照，Gateway 用于桌面端更新源）。 */}}
{{- define "opengent.objectstoreEnv" -}}
{{- if or .Values.objectstore.endpoint .Values.objectstore.silo.enabled }}
- name: OPENGENT_OBJECTSTORE__ENDPOINT
  value: {{ .Values.objectstore.endpoint | default (printf "%s-silo:9000" (include "opengent.fullname" .)) | quote }}
- name: OPENGENT_OBJECTSTORE__SECURE
  value: {{ ternary "false" (toString .Values.objectstore.secure) (and .Values.objectstore.silo.enabled (not .Values.objectstore.endpoint)) | quote }}
- name: OPENGENT_OBJECTSTORE__REGION
  value: {{ .Values.objectstore.region | quote }}
- name: OPENGENT_OBJECTSTORE__BUCKET
  value: {{ .Values.objectstore.bucket | quote }}
- name: OPENGENT_OBJECTSTORE__ADDRESSING_STYLE
  value: {{ ternary "path" .Values.objectstore.addressingStyle (and .Values.objectstore.silo.enabled (not .Values.objectstore.endpoint)) | quote }}
- name: OPENGENT_OBJECTSTORE__ACCESS_KEY
  valueFrom:
    secretKeyRef:
      name: {{ include "opengent.objectstoreSecretName" . }}
      key: access-key
- name: OPENGENT_OBJECTSTORE__SECRET_KEY
  valueFrom:
    secretKeyRef:
      name: {{ include "opengent.objectstoreSecretName" . }}
      key: secret-key
{{- end }}
{{- end }}


{{/* 模型网关环境变量：控制面仅需基础项（.full=false），Gateway 需要全部（.full=true）。 */}}
{{- define "opengent.modelGatewayEnv" -}}
{{- $mg := dict }}
{{- if kindIs "map" .root.Values.modelGateway }}
{{- $mg = .root.Values.modelGateway }}
{{- else if not (kindIs "invalid" .root.Values.modelGateway) }}
{{- fail "modelGateway must be a map or null" }}
{{- end }}
{{- $mgEnabled := false }}
{{- if hasKey $mg "enabled" }}
{{- if kindIs "bool" $mg.enabled }}
{{- $mgEnabled = $mg.enabled }}
{{- else if not (kindIs "invalid" $mg.enabled) }}
{{- fail "modelGateway.enabled must be a boolean (true or false)" }}
{{- end }}
{{- end }}
{{- $blockPrivateUpstreams := true }}
{{- if hasKey $mg "blockPrivateUpstreams" }}
{{- if kindIs "bool" $mg.blockPrivateUpstreams }}
{{- $blockPrivateUpstreams = $mg.blockPrivateUpstreams }}
{{- else if not (kindIs "invalid" $mg.blockPrivateUpstreams) }}
{{- fail "modelGateway.blockPrivateUpstreams must be a boolean (true or false)" }}
{{- end }}
{{- end }}
{{- if and $mgEnabled (not .root.Values.tunnel.credentialPublicAddr) }}
{{- fail "modelGateway.enabled requires tunnel.credentialPublicAddr (the model gateway is served on the credential listener, port 8446)" }}
{{- end }}
- name: OPENGENT_MODEL_GATEWAY__ENABLED
  value: {{ $mgEnabled | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__ATTEMPT_UNKNOWN_AFTER
  value: {{ $mg.attemptUnknownAfter | default "1h" | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__BACKEND_COST_SYNC_INTERVAL
  value: {{ $mg.backendCostSyncInterval | default "0s" | toString | quote }}
{{- $mismatch := $mg.pluginDigestMismatch | default .root.Values.gateway.pluginDigestMismatch | default "fail" }}
{{- if not (has $mismatch (list "fail" "disable_plugin")) }}
{{- fail "modelGateway.pluginDigestMismatch must be fail or disable_plugin" }}
{{- end }}
- name: OPENGENT_MODEL_GATEWAY__PLUGIN_DIGEST_MISMATCH
  value: {{ $mismatch | quote }}
{{- if .root.Values.sub2api.enabled }}
{{- $s2a := printf "%s-sub2api" (include "opengent.fullname" .root) }}
{{- $ns := .root.Release.Namespace }}
{{/* 平台自带 Sub2API：指向它的租户连接禁止使用 dedicated 级管理；列出各 Service DNS 写法。 */}}
- name: OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS
  value: {{ printf "http://%s:8080,http://%s.%s:8080,http://%s.%s.svc:8080,http://%s.%s.svc.cluster.local:8080" $s2a $s2a $ns $s2a $ns $s2a $ns | quote }}
{{- end }}
{{- if $mg.publicURL }}
{{- if not $mgEnabled }}
{{- fail "modelGateway.publicURL requires modelGateway.enabled" }}
{{- end }}
- name: OPENGENT_MODEL_GATEWAY__PUBLIC_URL
  value: {{ $mg.publicURL | quote }}
{{- if .full }}
- name: OPENGENT_MODEL_GATEWAY__PUBLIC_IP_RATE_LIMIT
  value: {{ $mg.publicIPRateLimit | int64 | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__PUBLIC_AUTH_FAILURE_LIMIT
  value: {{ $mg.publicAuthFailureLimit | int64 | toString | quote }}
{{- with $mg.trustedProxies }}
- name: OPENGENT_MODEL_GATEWAY__TRUSTED_PROXIES
  value: {{ join "," . | quote }}
{{- end }}
{{- end }}
{{- end }}
{{- if and .full $mgEnabled }}
- name: OPENGENT_MODEL_GATEWAY__MAX_REQUEST_BYTES
  value: {{ $mg.maxRequestBytes | default 134217728 | int64 | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__REQUEST_READ_TIMEOUT
  value: {{ $mg.requestReadTimeout | default "60s" | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__MAX_ATTEMPTS
  value: {{ $mg.maxAttempts | default 3 | int64 | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__ACCOUNT_MAX_CONCURRENCY
  value: {{ $mg.accountMaxConcurrency | int64 | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__ACCOUNT_MAX_RPM
  value: {{ $mg.accountMaxRPM | int64 | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__AFFINITY_TTL
  value: {{ $mg.affinityTTL | default "1h" | toString | quote }}
- name: OPENGENT_MODEL_GATEWAY__CONTINUATION_TTL
  value: {{ $mg.continuationTTL | default "168h" | toString | quote }}
{{- $lockout := $mg.managementLockoutRecovery | default "restart" }}
{{- if not (has $lockout (list "restart" "cooldown")) }}
{{- fail "modelGateway.managementLockoutRecovery must be restart or cooldown" }}
{{- end }}
- name: OPENGENT_MODEL_GATEWAY__MANAGEMENT_LOCKOUT_RECOVERY
  value: {{ $lockout | quote }}
{{- if gt (int $mg.metricsPort) 0 }}
- name: OPENGENT_MODEL_GATEWAY__METRICS_LISTEN_ADDR
  value: 0.0.0.0:{{ $mg.metricsPort | int }}
{{- end }}
{{- with $mg.pluginSandboxMode }}
- name: OPENGENT_MODEL_GATEWAY__PLUGIN_SANDBOX_MODE
  value: {{ . | quote }}
{{- end }}
- name: OPENGENT_MODEL_GATEWAY__BLOCK_PRIVATE_UPSTREAMS
  value: {{ $blockPrivateUpstreams | toString | quote }}
{{- with $mg.allowedPrivateUpstreams }}
- name: OPENGENT_MODEL_GATEWAY__ALLOWED_PRIVATE_UPSTREAMS
  value: {{ join "," . | quote }}
{{- end }}
{{- end }}
{{- end -}}

{{/* 中继连接器 peers 转成 OPENGENT_RELAY__PEERS（名称@host:port#指纹，逗号分隔）。 */}}
{{- define "opengent.relayPeers" -}}
{{- $items := list }}
{{- range . }}
{{- if or (not .name) (not .addr) (not .spkiSha256) }}
{{- fail "gateway.relay.peers[] needs name, addr and spkiSha256" }}
{{- end }}
{{- $items = append $items (printf "%s@%s#%s" .name .addr .spkiSha256) }}
{{- end }}
{{- join "," $items }}
{{- end -}}

{{/* 平台内置镜像仓库令牌签名 Secret。 */}}
{{- define "opengent.registrySecretName" -}}
{{- .Values.registry.existingSecret | default (printf "%s-registry-token" (include "opengent.fullname" .)) -}}
{{- end }}

{{/* 控制面的平台仓库与构建服务环境变量。 */}}
{{- define "opengent.registryEnv" -}}
- name: OPENGENT_IMAGE_BUILD__ENABLED
  value: {{ .Values.imageBuild.enabled | toString | quote }}
{{- if not (kindIs "invalid" .Values.imageBuild.allowTenantBuilders) }}
- name: OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS
  value: {{ .Values.imageBuild.allowTenantBuilders | toString | quote }}
{{- end }}
{{- if not (kindIs "invalid" .Values.imageBuild.requireSandboxedBuilders) }}
- name: OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS
  value: {{ .Values.imageBuild.requireSandboxedBuilders | toString | quote }}
{{- end }}
{{- if not (kindIs "invalid" .Values.imageBuild.trivyDBRepository) }}
- name: OPENGENT_IMAGE_BUILD__TRIVY_DB_REPOSITORY
  value: {{ .Values.imageBuild.trivyDBRepository | quote }}
{{- end }}
{{- if not (kindIs "invalid" .Values.imageBuild.trivyJavaDBRepository) }}
- name: OPENGENT_IMAGE_BUILD__TRIVY_JAVA_DB_REPOSITORY
  value: {{ .Values.imageBuild.trivyJavaDBRepository | quote }}
{{- end }}
{{- if .Values.registry.enabled }}
- name: OPENGENT_REGISTRY__ENABLED
  value: "true"
- name: OPENGENT_REGISTRY__HOST
  value: {{ .Values.registry.host | default (urlParse .Values.publicURL).host | quote }}
- name: OPENGENT_REGISTRY__NAMESPACE
  value: {{ .Values.registry.namespace | quote }}
- name: OPENGENT_REGISTRY__TOKEN_KEY_FILE
  value: /etc/opengent/registry/token.key
- name: OPENGENT_REGISTRY__TOKEN_CERT_FILE
  value: /etc/opengent/registry/token.crt
- name: OPENGENT_REGISTRY__URL
  value: {{ printf "http://%s-registry:5000" (include "opengent.fullname" .) | quote }}
{{- end }}
{{- end }}

{{/* 控制面的 Runtime 启动引导与镜像自描述清单读取配置（D-131）。 */}}
{{- define "opengent.runtimeEnv" -}}
{{- $rt := .Values.runtime | default dict }}
{{- $ref := trim (default "" $rt.bootstrapImageRef) }}
{{- $manifest := trim (default "" $rt.bootstrapManifestFile) }}
{{- if and $ref (not (regexMatch "^[^@\\s]+@sha256:[0-9a-f]{64}$" $ref)) }}
{{- fail "runtime.bootstrapImageRef must be pinned by digest (repo@sha256:<64 hex>)" }}
{{- end }}
{{- if and $manifest (not $ref) }}
{{- fail "runtime.bootstrapManifestFile requires runtime.bootstrapImageRef" }}
{{- end }}
{{- if $ref }}
- name: OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF
  value: {{ $ref | quote }}
{{- end }}
{{- if $manifest }}
- name: OPENGENT_RUNTIME__BOOTSTRAP_MANIFEST_FILE
  value: {{ $manifest | quote }}
{{- end }}
{{- with $rt.privateRegistries }}
- name: OPENGENT_RUNTIME__PRIVATE_REGISTRIES
  value: {{ join "," . | quote }}
{{- end }}
{{- with $rt.insecureRegistries }}
- name: OPENGENT_RUNTIME__INSECURE_REGISTRIES
  value: {{ join "," . | quote }}
{{- end }}
{{- end }}
