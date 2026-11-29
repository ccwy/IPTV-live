#!/bin/bash
#
# build-spk.sh — Build Synology DSM7 SPK package for IPTV Live
#
# Usage: ./build-spk.sh <version> <arch> <binary_path>
#   version:      IPTV Live version (e.g. 1.0.0)
#   arch:         Target architecture: x64, arm64
#   binary_path:  Path to the linux IPTV-live binary (single static binary)
#
set -euo pipefail

VERSION="${1:?Usage: build-spk.sh <version> <arch> <binary_path>}"
ARCH="${2:?arch must be x64 or arm64}"
BINARY_PATH="${3:?binary_path is required}"

# DSM 版本号必须为「数字点分」；规范化为 X.Y.Z（不足补 .0，非法回退 1.0.0，可保留 -构建号）
# VERSION  = 规整后的 X.Y.Z，写进 SPK 内 INFO（DSM 要求纯数字）
# FILE_VER = 原始版本段（如 4.2），用于 SPK 文件名，保证与 tag / Release 正文 / docker 一致
_ver="$VERSION"; _build=""
case "$_ver" in *-[0-9]*) _build="-${_ver##*-}" ;; esac
_core="${_ver%%-*}"
FILE_VER="${_core#v}"
if echo "$_core" | grep -Eq '^[0-9]+(\.[0-9]+){0,3}$'; then
  VERSION=$(printf '%s' "$_core" | awk -F. -v b="$_build" '{printf "%d.%d.%d%s", $1, ($2==""?0:$2), ($3==""?0:$3), b}')
else
  echo "WARN: 版本号 '$VERSION' 不符合 DSM 数字格式，改用 1.0.0"
  VERSION="1.0.0"
  FILE_VER="1.0.0"
fi

PKG_NAME="iptvlive"
DISPLAY_NAME="IPTV Live"
DSM_APPNAME="SYNO.SDS.IptvLive.Application"
WEB_PORT="19890"
REPO_ROOT="$(cd "$(dirname "$0")" && pwd)"

# ── DSM arch platform codes per architecture ─────────────────────────
case "$ARCH" in
  x64)
    DSM_ARCH="apollolake avoton braswell broadwell broadwellnk broadwellnkv2 broadwellntbap bromolow cedarview denverton dockerx64 epyc7002 geminilake grantley kvmx64 purley r1000 v1000 x86 x86_64"
    ARCH_TAG="x86_x64"
    ;;
  arm64)
    DSM_ARCH="armada37xx armada7040 armada8080 rtd1296 rtd1619 rtd1619b"
    ARCH_TAG="arm64"
    ;;
  *)
    echo "ERROR: Unsupported arch: $ARCH (use x64 or arm64)"; exit 1 ;;
esac

# SPK 文件名：iptv-live_dsm7_<架构>_v<版本>.spk，如 iptv-live_dsm7_x86_x64_v4.3.spk
SPK_FILE="iptv-live_dsm7_${ARCH_TAG}_v${FILE_VER}.spk"

WORK_DIR="$(mktemp -d)"
STAGING_DIR="$(mktemp -d)"
trap "rm -rf $WORK_DIR $STAGING_DIR" EXIT

echo "=== Building IPTV Live SPK ==="
echo "  Version: $VERSION"
echo "  Arch:    $ARCH"
echo "  Binary:  $BINARY_PATH"

# ── 1. Prepare staging (package.tgz contents: bin/ config/ ui/) ─────
mkdir -p "$STAGING_DIR/bin" "$STAGING_DIR/config" "$STAGING_DIR/ui/images"

cp "$BINARY_PATH" "$STAGING_DIR/bin/iptvlive"
chmod 755 "$STAGING_DIR/bin/iptvlive"

# Startup wrapper: loads user-editable env file then execs the binary
cat > "$STAGING_DIR/bin/start-iptvlive.sh" << 'WRAPEOF'
#!/bin/sh
# IPTV Live 启动包装：加载用户 env 配置后启动二进制
BIN_DIR="$(dirname "$0")"
PKG_VAR="${SYNOPKG_PKGVAR:-/var/packages/iptvlive/var}"
ENV_FILE="${IPTV_ENV_FILE:-$PKG_VAR/config/iptvlive.env}"
if [ -f "$ENV_FILE" ]; then
  set -a
  . "$ENV_FILE"
  set +a
fi
export PORT="${PORT:-19890}"
exec "$BIN_DIR/iptvlive"
WRAPEOF
chmod 755 "$STAGING_DIR/bin/start-iptvlive.sh"

# Default env config (will be synced to var/config by installer)
cp "$REPO_ROOT/config/iptvlive.env" "$STAGING_DIR/config/iptvlive.env"
chmod 644 "$STAGING_DIR/config/iptvlive.env"

# UI config + images
cp "$REPO_ROOT/ui/config" "$STAGING_DIR/ui/config"
chmod 755 "$STAGING_DIR/ui/config"
cp "$REPO_ROOT"/ui/images/*.png "$STAGING_DIR/ui/images/" 2>/dev/null || true
chmod 755 "$STAGING_DIR/ui/images/"*.png 2>/dev/null || true

# ── 2. Create package.tgz (files at root level, no ./ prefix) ───────
cd "$STAGING_DIR"
tar cpf - --sort=name --owner=root --group=root bin config ui | gzip -n > "$WORK_DIR/package.tgz"
cd - > /dev/null

CHECKSUM=$(md5sum "$WORK_DIR/package.tgz" | cut -d' ' -f1)
echo "  package.tgz MD5: $CHECKSUM"

# ── 3. Create INFO ──────────────────────────────────────────────────
cat > "$WORK_DIR/INFO" << INFOEOF
package="${PKG_NAME}"
version="${VERSION}"
description="IPTV Live — Go 代理 + hls.js 的 IPTV 网页播放器。安装后访问 http://<NAS-IP>:${WEB_PORT}"
displayname="${DISPLAY_NAME}"
maintainer="ccwy"
maintainer_url="https://github.com/ccwy/IPTV-live"
distributor="ccwy"
distributor_url="https://github.com/ccwy/IPTV-live"
helpurl="https://github.com/ccwy/IPTV-live"
arch="${DSM_ARCH}"
os_min_ver="7.0-41890"
dsmappname="${DSM_APPNAME}"
dsmuidir="ui"
checksum="${CHECKSUM}"
INFOEOF
chmod 755 "$WORK_DIR/INFO"

# ── 4. Copy scripts, conf, wizard, icons ────────────────────────────
mkdir -p "$WORK_DIR/scripts" "$WORK_DIR/conf" "$WORK_DIR/WIZARD_UIFILES"
for f in functions installer service-setup start-stop-status preinst postinst preuninst postuninst preupgrade postupgrade; do
  cp "$REPO_ROOT/scripts/$f" "$WORK_DIR/scripts/$f"
done
chmod 755 "$WORK_DIR/scripts/"*

cp "$REPO_ROOT/conf/privilege" "$WORK_DIR/conf/privilege"
cp "$REPO_ROOT/conf/resource" "$WORK_DIR/conf/resource"
chmod 755 "$WORK_DIR/conf/"*

cp "$REPO_ROOT/WIZARD_UIFILES/"* "$WORK_DIR/WIZARD_UIFILES/"
chmod 755 "$WORK_DIR/WIZARD_UIFILES/"*

cp "$REPO_ROOT/icons/PACKAGE_ICON.PNG" "$WORK_DIR/PACKAGE_ICON.PNG"
cp "$REPO_ROOT/icons/PACKAGE_ICON_256.PNG" "$WORK_DIR/PACKAGE_ICON_256.PNG"
chmod 755 "$WORK_DIR/PACKAGE_ICON.PNG" "$WORK_DIR/PACKAGE_ICON_256.PNG"

# ── 5. Assemble SPK (outer tar) ─────────────────────────────────────
cd "$WORK_DIR"
tar cpf "$REPO_ROOT/$SPK_FILE" --sort=name --owner=root --group=root \
  package.tgz INFO scripts WIZARD_UIFILES conf PACKAGE_ICON.PNG PACKAGE_ICON_256.PNG
cd - > /dev/null

echo ""
echo "=== Done ==="
echo "  Output: $SPK_FILE ($(du -h "$REPO_ROOT/$SPK_FILE" | cut -f1))"

# Verify checksum
INFO_CS=$(grep '^checksum=' "$WORK_DIR/INFO" | cut -d'"' -f2)
ACT_CS=$(md5sum "$WORK_DIR/package.tgz" | cut -d' ' -f1)
if [ "$INFO_CS" = "$ACT_CS" ]; then echo "  Checksum: VALID"; else echo "  Checksum: MISMATCH"; exit 1; fi
