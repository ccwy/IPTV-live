#!/bin/bash
#
# build-all.sh — 从 IPTV-live 源码交叉编译 x64/arm64 两个静态二进制，并分别打包为 SPK
#
# Usage: ./build-all.sh [IPTV-live源码目录] [版本号]
#   IPTV-live源码目录  默认 ../IPTV-live
#   版本号            默认取源码 git describe（去掉前缀 v），否则 0.0.0
#
set -euo pipefail

IPTV_SRC="${1:-$(cd "$(dirname "$0")/.." && pwd)}"
REPO_ROOT="$(cd "$(dirname "$0")" && pwd)"
VERSION="${2:-}"
if [ -z "$VERSION" ]; then
  VERSION="$(git -C "$IPTV_SRC" describe --tags --always 2>/dev/null || echo 0.0.0)"
  VERSION="${VERSION#v}"
fi
command -v go >/dev/null || { echo "ERROR: 未找到 go"; exit 1; }
[ -f "$IPTV_SRC/backend/main.go" ] || { echo "ERROR: '$IPTV_SRC' 不像 IPTV-live 源码目录（缺 backend/main.go）"; exit 1; }

echo "IPTV source : $IPTV_SRC"
echo "Version     : $VERSION"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

for ARCH in x64 arm64; do
  case "$ARCH" in
    x64)   GOARCH=amd64 ;;
    arm64) GOARCH=arm64 ;;
  esac
  echo ""
  echo "=== 编译 $ARCH (GOOS=linux GOARCH=$GOARCH) ==="
  ( cd "$IPTV_SRC" && CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" \
      go build -trimpath -ldflags "-s -w" -o "$WORK/iptvlive-$ARCH" . )
  echo "=== 打包 $ARCH SPK ==="
  ( cd "$REPO_ROOT" && ./build-spk.sh "$VERSION" "$ARCH" "$WORK/iptvlive-$ARCH" )
done

echo ""
echo "=== 完成，产物 ==="
ls -la "$REPO_ROOT"/*.spk
