#!/usr/bin/env bash
# 当前桌面交付的自签名材料（M3 D2，D-087；见 docs/runtime/ops-desktop-release.md）。
#
#   scripts/desktop-dev-signing.sh init             生成自签代码签名证书（导入独立的钥匙串文件）与 GPG 签名密钥
#   scripts/desktop-dev-signing.sh unlock           解锁独立钥匙串（构建前执行）
#   scripts/desktop-dev-signing.sh env              输出构建 macOS 包所需的环境变量（eval "$(… env)"）
#   scripts/desktop-dev-signing.sh export-windows   从现有 signing.p12 导出 signing.pfx 与公共 signing.cer
#   scripts/desktop-dev-signing.sh import-macos     将已有 signing.p12 导入独立钥匙串（可恢复 init 的导入失败）
#   scripts/desktop-dev-signing.sh checksums DIR    为 DIR 中的 Linux 包生成 SHA256SUMS 并用 GPG 密钥签名
#
# 所有材料放在 OPENGENT_DEV_SIGNING_DIR（默认 ~/.opengent-dev-signing，权限 0700）：不修改登录钥匙串、
# 不加入钥匙串搜索列表、不使用 ~/.gnupg。私钥、含私钥的证书容器与口令不得入库、写入日志或随安装包分发；
# CI 中以密钥库保存 signing.p12 与其密码。公开证书与 GPG 公钥可供核对；自签名不提供系统默认信任。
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
  # 代码签名证书：自签、仅限代码签名用途，有效期 825 天。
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
  # PKCS#12 与 PFX 是同一格式；保留原私钥与密码，无需导出明文私钥。
  # 从容器提取公共证书，避免 cert.pem 与已有 signing.p12 不一致。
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
  *)
    sed -n '2,12p' "$0" >&2
    exit 2
    ;;
esac
