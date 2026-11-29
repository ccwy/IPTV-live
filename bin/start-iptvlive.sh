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
