#!/usr/bin/env bash
# 桌面交付自签名材料管理（见 docs/runtime/dev-desktop-release.md）。
#
#   scripts/desktop-dev-signing.sh init             生成自签代码签名证书（独立钥匙串）与 GPG 密钥
#   scripts/desktop-dev-signing.sh unlock           解锁独立钥匙串（构建前执行）
#   scripts/desktop-dev-signing.sh env              输出 macOS 构建环境变量（eval "$(… env)"）
#   scripts/desktop-dev-signing.sh export-windows   从 signing.p12 导出 signing.pfx 与 signing.cer
#   scripts/desktop-dev-signing.sh import-macos     将已有 signing.p12 导入独立钥匙串
#   scripts/desktop-dev-signing.sh checksums DIR    为 Linux 包生成并签名 SHA256SUMS
#   scripts/desktop-dev-signing.sh preflight        校验 t3code 工作区干净、已推送且 SDK 副本已同步
#
# 材料存放于 OPENGENT_DEV_SIGNING_DIR（默认 ~/.opengent-dev-signing，0700），不触碰登录钥匙串或 ~/.gnupg；私钥与口令不得入库或输出日志。
set -euo pipefail

dir=${OPENGENT_DEV_SIGNING_DIR:-$HOME/.opengent-dev-signing}
name=${OPENGENT_DEV_SIGNING_NAME:-OpenGent Dev Signing}
keychain=$dir/signing.keychain-db
gnupg=$dir/gnupg

need() { command -v "$1" >/dev/null 2>&1 || { echo "missing tool: $1" >&2; exit 1; }; }

import_macos() {
  need security
  [ -s "$dir/signing.p12" ] && [ -s "$dir/p12-password" ] || {
    echo "run init first (signing.p12 and p12-password are required)" >&2
    exit 1
  }
  umask 077
  if [ ! -e "$keychain" ]; then
    need openssl
    [ -s "$dir/keychain-password" ] || openssl rand -hex 24 >"$dir/keychain-password"
    security create-keychain -p "$(cat "$dir/keychain-password")" "$keychain"
  fi
  security set-keychain-settings "$keychain"
  security unlock-keychain -p "$(cat "$dir/keychain-password")" "$keychain"
  security import "$dir/signing.p12" -k "$keychain" -f pkcs12 \
    -P "$(cat "$dir/p12-password")" -T /usr/bin/codesign >/dev/null
  security set-key-partition-list -S apple-tool:,apple:,codesign: -s \
    -k "$(cat "$dir/keychain-password")" "$keychain" >/dev/null
}

init() {
  need openssl
  if [ -e "$dir/cert.pem" ]; then
    echo "already initialized: $dir" >&2
    exit 1
  fi
  mkdir -p "$dir"
  chmod 700 "$dir"
  umask 077
  openssl req -x509 -newkey rsa:3072 -sha256 -days 825 -nodes \
    -keyout "$dir/key.pem" -out "$dir/cert.pem" \
    -subj "/CN=$name/O=OpenGent Development" \
    -addext "basicConstraints=critical,CA:false" \
    -addext "keyUsage=critical,digitalSignature" \
    -addext "extendedKeyUsage=critical,codeSigning" 2>/dev/null
  openssl rand -hex 24 >"$dir/p12-password"
  # macOS 的 security 只认传统 PKCS#12 算法。
  openssl pkcs12 -export -inkey "$dir/key.pem" -in "$dir/cert.pem" -name "$name" \
    -keypbe PBE-SHA1-3DES -certpbe PBE-SHA1-3DES -macalg sha1 \
    -passout file:"$dir/p12-password" -out "$dir/signing.p12"
  rm -f "$dir/key.pem"

  if [ "$(uname -s)" = Darwin ]; then
    import_macos
  fi

  if command -v gpg >/dev/null 2>&1; then
    mkdir -p "$gnupg"
    chmod 700 "$gnupg"
    gpg --homedir "$gnupg" --batch --passphrase '' \
      --quick-generate-key "$name <dev-signing@opengent.invalid>" rsa3072 sign 2y >/dev/null 2>&1
    gpg --homedir "$gnupg" --armor --export >"$dir/gpg-public.asc"
  else
    echo "gpg not found: Linux checksums will be generated without a signature" >&2
  fi

  echo "initialized $dir"
  openssl x509 -in "$dir/cert.pem" -noout -subject -enddate -fingerprint -sha256
}

unlock() {
  security unlock-keychain -p "$(cat "$dir/keychain-password")" "$keychain"
}

print_env() {
  [ -e "$keychain" ] || { echo "run init first" >&2; exit 1; }
  printf 'export OPENGENT_MAC_SIGN_IDENTITY=%q\n' "$name"
  printf 'export OPENGENT_MAC_SIGN_KEYCHAIN=%q\n' "$keychain"
}

export_windows() {
  local certificate_tmp
  need openssl
  [ -s "$dir/signing.p12" ] && [ -s "$dir/p12-password" ] || {
    echo "run init first (signing.p12 and p12-password are required)" >&2
    exit 1
  }
  umask 077
  # 复用原 PKCS#12 容器（与 PFX 同格式，不导出明文私钥），并从容器直接提取证书保持一致。
  certificate_tmp=$(mktemp "$dir/.windows-cert.XXXXXX")
  if ! openssl pkcs12 -in "$dir/signing.p12" -passin file:"$dir/p12-password" -clcerts -nokeys |
    openssl x509 -outform DER -out "$certificate_tmp"; then
    rm -f "$certificate_tmp"
    exit 1
  fi
  mv "$certificate_tmp" "$dir/signing.cer"
  cp "$dir/signing.p12" "$dir/signing.pfx"
  chmod 600 "$dir/signing.pfx" "$dir/signing.cer"
  echo "exported $dir/signing.pfx and $dir/signing.cer"
  echo "Securely transfer signing.pfx, signing.cer and p12-password to OPENGENT_DEV_SIGNING_DIR on Windows."
  echo 'Then run: powershell -NoProfile -ExecutionPolicy Bypass -File scripts/desktop-dev-signing.ps1 Build -Arch x64'
  echo "Self-signed certificates do not establish public trust or bypass SmartScreen."
}

checksums() {
  local out=${1:?usage: checksums DIR}
  (
    cd "$out"
    shopt -s nullglob
    files=(*.AppImage *.deb *.rpm *.tar.gz)
    [ ${#files[@]} -gt 0 ] || { echo "no Linux packages in $out" >&2; exit 1; }
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "${files[@]}"; else shasum -a 256 "${files[@]}"; fi >SHA256SUMS
  )
  if [ -d "$gnupg" ]; then
    gpg --homedir "$gnupg" --batch --yes --armor --detach-sign --output "$out/SHA256SUMS.asc" "$out/SHA256SUMS"
    echo "signed $out/SHA256SUMS"
  else
    echo "wrote $out/SHA256SUMS (unsigned: no development GPG key)"
  fi
}

case "${1:-}" in
  init) init ;;
  unlock) unlock ;;
  env) print_env ;;
  export-windows) export_windows ;;
  import-macos) import_macos ;;
  checksums) checksums "${2:-}" ;;
  preflight)
    root=$(cd "$(dirname "$0")/.." && pwd)
    if [ "${OPENGENT_ALLOW_DIRTY:-}" = "1" ]; then
      "$root/scripts/t3code-preflight.sh"
    else
      "$root/scripts/t3code-preflight.sh" --require-clean --require-pushed --require-sdk-sync
    fi
    ;;
  *)
    sed -n '2,12p' "$0" >&2
    exit 2
    ;;
esac
