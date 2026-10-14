#!/usr/bin/env bash
# 开发测试阶段桌面安装包的自签名材料（M3 D2，正式证书到位前；见 docs/runtime/ops-desktop-release.md）。
#
#   scripts/desktop-dev-signing.sh init             生成自签代码签名证书（导入独立的钥匙串文件）与 GPG 签名密钥
#   scripts/desktop-dev-signing.sh unlock           解锁独立钥匙串（构建前执行）
#   scripts/desktop-dev-signing.sh env              输出构建 macOS 包所需的环境变量（eval "$(… env)"）
#   scripts/desktop-dev-signing.sh checksums DIR    为 DIR 中的 Linux 包生成 SHA256SUMS 并用开发 GPG 密钥签名
#
# 所有材料放在 OPENGENT_DEV_SIGNING_DIR（默认 ~/.opengent-dev-signing，权限 0700）：不修改登录钥匙串、
# 不加入钥匙串搜索列表、不使用 ~/.gnupg。这些证书与密钥只用于开发测试，不得用于对外分发，也不得提交到仓库；
# CI 中以密钥库保存 signing.p12 与其密码。
set -euo pipefail

dir=${OPENGENT_DEV_SIGNING_DIR:-$HOME/.opengent-dev-signing}
name=${OPENGENT_DEV_SIGNING_NAME:-OpenGent Dev Signing}
keychain=$dir/signing.keychain-db
gnupg=$dir/gnupg

need() { command -v "$1" >/dev/null 2>&1 || { echo "missing tool: $1" >&2; exit 1; }; }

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
    need security
    openssl rand -hex 24 >"$dir/keychain-password"
    security create-keychain -p "$(cat "$dir/keychain-password")" "$keychain"
    security set-keychain-settings "$keychain" # 不自动锁定
    security unlock-keychain -p "$(cat "$dir/keychain-password")" "$keychain"
    security import "$dir/signing.p12" -k "$keychain" -f pkcs12 \
      -P "$(cat "$dir/p12-password")" -T /usr/bin/codesign >/dev/null
    security set-key-partition-list -S apple-tool:,apple:,codesign: -s \
      -k "$(cat "$dir/keychain-password")" "$keychain" >/dev/null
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
  checksums) checksums "${2:-}" ;;
  *)
    sed -n '2,12p' "$0" >&2
    exit 2
    ;;
esac
