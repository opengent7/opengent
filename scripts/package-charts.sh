#!/usr/bin/env bash
# 打包平台 Chart 与 Operator Chart（发布到 GitHub Releases，D-054）。
#   scripts/package-charts.sh <版本> <输出目录>
# 版本是发布标签（v0.2.0 → Chart 0.2.0，appVersion v0.2.0，与镜像标签一致）；规则同 server/internal/version.ChartVersion。
set -euo pipefail
version=${1:?usage: package-charts.sh <version> <out-dir>}
out=${2:?usage: package-charts.sh <version> <out-dir>}
case "$version" in
  v[0-9]*) chart_version=${version#v} ;;
  *) echo "charts are released for v* tags only, got $version" >&2; exit 2 ;;
esac
root=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$out"
yaml_doc() {
  local kind=$1 name=$2
  awk -v k="$kind" -v n="$name" '
    function flush() {
      if (doc != "" && has_k && has_n) { printf "%s", doc; found = 1 }
      doc = ""; has_k = 0; has_n = 0
    }
    /^---$/ { flush(); next }
    {
      doc = doc $0 "\n"
      if ($0 == "kind: " k) has_k = 1
      if ($0 == "  name: " n) has_n = 1
    }
    END { flush(); exit (found ? 0 : 1) }
  '
}
for chart in opengent opengent-operator; do
  helm lint "$root/deploy/helm/$chart" --namespace opengent-system >/dev/null
  if [ "$chart" = opengent ]; then
    # 模型网关插件打开时也要能渲染；没有代换端点地址时必须失败（templates/_helpers.tpl opengent.modelGatewayEnv）。
    helm lint "$root/deploy/helm/$chart" --namespace opengent-system --set modelGateway.enabled=true >/dev/null
    if helm template t "$root/deploy/helm/$chart" --set modelGateway.enabled=true --set tunnel.credentialPublicAddr= >/dev/null 2>&1; then
      echo "modelGateway.enabled without tunnel.credentialPublicAddr must fail" >&2; exit 1
    fi
    # 公网中继连接器（D-080）打开时也要能渲染；缺少指纹时必须失败。
    relay_peer="gateway.relay.peers[0].name=hk-1,gateway.relay.peers[0].addr=relay.example.com:7443"
    helm lint "$root/deploy/helm/$chart" --namespace opengent-system \
      --set "$relay_peer,gateway.relay.peers[0].spkiSha256=$(printf '0%.0s' $(seq 64)),gateway.relay.metricsPort=9465" >/dev/null
    if helm template t "$root/deploy/helm/$chart" --set "$relay_peer" >/dev/null 2>&1; then
      echo "gateway.relay.peers without spkiSha256 must fail" >&2; exit 1
    fi
    # Runtime 启动引导配置校验（D-131）：必须使用固定 digest，且 manifest 文件依赖 bootstrapImageRef。
    helm lint "$root/deploy/helm/$chart" --namespace opengent-system \
      --set runtime.bootstrapImageRef= >/dev/null
    if helm template t "$root/deploy/helm/$chart" --set runtime.bootstrapImageRef=registry.example.com/opengent/runtime:v0.1.15 >/dev/null 2>&1; then
      echo "tag-only runtime.bootstrapImageRef must fail" >&2; exit 1
    fi
    if helm template t "$root/deploy/helm/$chart" --set runtime.bootstrapImageRef= --set runtime.bootstrapManifestFile=/etc/opengent/runtime.json >/dev/null 2>&1; then
      echo "runtime.bootstrapManifestFile without runtime.bootstrapImageRef must fail" >&2; exit 1
    fi
    # Gateway 默认 CORS 白名单必须保留桌面端 Origin（t3code://app），防止桌面端登录恢复或实例预检 403。
    gw_tpl=$(helm template t "$root/deploy/helm/$chart" -s templates/gateway.yaml)
    if ! grep -q 't3code://app' <<<"$gw_tpl"; then
      echo "gateway default OPENGENT_HTTP__ALLOWED_ORIGINS must include t3code://app" >&2; exit 1
    fi
    # Gateway wait-for-database 必须等待 Chart 要求的最低 goose 迁移版本，且拒绝非法版本号。
    req_mig=$(tr -d '[:space:]' < "$root/deploy/helm/$chart/files/required-migration-version")
    if [ -z "$req_mig" ] || ! grep -q "goose_db_version.*>= $req_mig" <<<"$gw_tpl"; then
      echo "gateway wait-for-database must wait for goose_db_version >= $req_mig" >&2; exit 1
    fi
    if helm template t "$root/deploy/helm/$chart" --set database.requiredMigrationVersion=not-a-number >/dev/null 2>&1; then
      echo "non-numeric database.requiredMigrationVersion must fail" >&2; exit 1
    fi
    # 禁止在 existingSecret 模式下同时明文传入 database.url 或 mail.password，防止凭据落入 PodSpec。
    if helm template t "$root/deploy/helm/$chart" --set secrets.existingSecret=my-sec --set database.url=postgres://u:p@h/db >/dev/null 2>&1; then
      echo "database.url alongside secrets.existingSecret must fail" >&2; exit 1
    fi
    if helm template t "$root/deploy/helm/$chart" --set secrets.existingSecret=my-sec --set mail.smtpAddr=smtp:25 --set mail.password=secret >/dev/null 2>&1; then
      echo "mail.password alongside secrets.existingSecret must fail" >&2; exit 1
    fi
    # SSO v2 开关必须暴露到 server PodSpec，默认 false，显式开启渲染为 true（D-151 §9.19）。
    srv_default=$(helm template t "$root/deploy/helm/$chart" -s templates/server.yaml)
    if ! grep -A1 'name: OPENGENT_AUTH__SSO_FLOW_V2' <<<"$srv_default" | grep -q 'value: "false"'; then
      echo "server default OPENGENT_AUTH__SSO_FLOW_V2 must be false" >&2; exit 1
    fi
    srv_v2=$(helm template t "$root/deploy/helm/$chart" -s templates/server.yaml --set auth.ssoFlowV2=true)
    if ! grep -A1 'name: OPENGENT_AUTH__SSO_FLOW_V2' <<<"$srv_v2" | grep -q 'value: "true"'; then
      echo "server auth.ssoFlowV2=true must render OPENGENT_AUTH__SSO_FLOW_V2=true" >&2; exit 1
    fi
    # 兼容旧版 --reuse-values 升级（新增嵌套键为 nil 时不得崩溃，且保持默认 PDB 与私网拦截渲染）。
    platform_reuse=$(helm template t "$root/deploy/helm/$chart" \
      --set server.replicas=2 --set gateway.replicas=2 --set redis.bundled.enabled=true \
      --set server.pdb=null --set gateway.pdb=null --set gateway.plugins=null \
      --set auth=null --set targets=null --set modelGateway.blockPrivateUpstreams=null --set runtime=null)
    if ! yaml_doc PodDisruptionBudget t-opengent-server <<<"$platform_reuse" >/dev/null || \
       ! yaml_doc PodDisruptionBudget t-opengent-gateway <<<"$platform_reuse" >/dev/null; then
      echo "opengent chart must render server & gateway PDBs when server.pdb/gateway.pdb are nil (--reuse-values)" >&2; exit 1
    fi
    platform_reuse_srv=$(yaml_doc Deployment t-opengent-server <<<"$platform_reuse") || {
      echo "opengent chart missing Deployment/t-opengent-server under --reuse-values" >&2; exit 1
    }
    platform_reuse_gw=$(yaml_doc Deployment t-opengent-gateway <<<"$platform_reuse") || {
      echo "opengent chart missing Deployment/t-opengent-gateway under --reuse-values" >&2; exit 1
    }
    if ! grep -A1 'name: OPENGENT_TARGETS__BLOCK_PRIVATE_TARGETS' <<<"$platform_reuse_srv" | grep -q 'value: "true"'; then
      echo "opengent server Deployment must default OPENGENT_TARGETS__BLOCK_PRIVATE_TARGETS=true when targets is nil (--reuse-values)" >&2; exit 1
    fi
    if ! grep -A1 'name: OPENGENT_MODEL_GATEWAY__BLOCK_PRIVATE_UPSTREAMS' <<<"$platform_reuse_gw" | grep -q 'value: "true"'; then
      echo "opengent gateway Deployment must default OPENGENT_MODEL_GATEWAY__BLOCK_PRIVATE_UPSTREAMS=true when modelGateway.blockPrivateUpstreams is nil (--reuse-values)" >&2; exit 1
    fi
  elif [ "$chart" = opengent-operator ]; then
    # 兼容旧版 --reuse-values 升级（v0.1.15 无 pdb/metricsService/admissionPolicies/security 键）。
    op_reuse=$(helm template t "$root/deploy/helm/$chart" --namespace opengent-system \
      --set pdb=null --set metricsService=null --set admissionPolicies=null --set security=null)
    if ! yaml_doc PodDisruptionBudget opengent-operator <<<"$op_reuse" >/dev/null; then
      echo "opengent-operator chart must render default PDB when pdb is nil (--reuse-values)" >&2; exit 1
    fi
    if ! yaml_doc Service opengent-operator-metrics <<<"$op_reuse" >/dev/null; then
      echo "opengent-operator chart must render default metrics Service when metricsService is nil (--reuse-values)" >&2; exit 1
    fi
    op_disabled=$(helm template t "$root/deploy/helm/$chart" --namespace opengent-system \
      --set pdb.enabled=false --set metricsService.enabled=false)
    if yaml_doc PodDisruptionBudget opengent-operator <<<"$op_disabled" >/dev/null || \
       yaml_doc Service opengent-operator-metrics <<<"$op_disabled" >/dev/null; then
      echo "opengent-operator chart must suppress PDB and metrics Service when explicitly disabled" >&2; exit 1
    fi
  fi
  helm package "$root/deploy/helm/$chart" --version "$chart_version" --app-version "$version" -d "$out" >/dev/null
done
sha256_cmd() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }
(cd "$out" && sha256_cmd opengent-"$chart_version".tgz opengent-operator-"$chart_version".tgz > charts-"$chart_version".sha256)
ls "$out"
