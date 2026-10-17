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
for chart in opengent opengent-operator; do
  helm lint "$root/deploy/helm/$chart" --namespace opengent-system >/dev/null
  helm package "$root/deploy/helm/$chart" --version "$chart_version" --app-version "$version" -d "$out" >/dev/null
done
(cd "$out" && sha256sum opengent-"$chart_version".tgz opengent-operator-"$chart_version".tgz > charts-"$chart_version".sha256)
ls "$out"
