# 群晖 DSM7 套件打包（IPTV Live）

把本仓库的 IPTV-live（Go 单静态二进制）打包为 Synology DSM 7 套件（SPK）。构建入口在 CI 工作流 `.github/workflows/docker-build.yml` 的 `build-spk` 作业；也可本地构建。

## 产物

- `iptv-live_dsm7_x86_x64_<version>.spk`（Intel/AMD x86_64）
- `iptv-live_dsm7_arm64_<version>.spk`（ARM64）

## 本地构建

需本机有 `go`：

```bash
# 在仓库根执行：自动交叉编译 x64/arm64 并打包（版本默认取 git describe，也可显式指定）
./dsm7/build-all.sh . 1.5.13
# 产物在 dsm7/ 目录
```

仅打包已有二进制：

```bash
./dsm7/build-spk.sh <version> <x64|arm64> <binary_path>
```

## 安装与配置

1. DSM 套件中心 → 手动安装 → 选择对应架构 SPK
2. 安装后访问 `http://<NAS-IP>:19890`
3. 配置：编辑 `/var/packages/iptvlive/var/config/iptvlive.env`（PORT / PLAYLISTS / UPSTREAM_UA / ALLOW_PRIVATE_TARGETS / ALLOW_PRIVATE_NETWORK / UPSTREAM_TLS_SKIP_VERIFY / LOG_LEVEL / MIGU_USER_ID / MIGU_TOKEN / MIGU_RATE_TYPE），在套件中心停止/启动生效；安装向导源1 与 env 模板的 PLAYLISTS 默认均为咪咕源 `migu://`
4. 日志：`/var/packages/iptvlive/var/iptvlive.log`

## 结构

```
dsm7/
├── build-spk.sh        # 组装单个 SPK（INFO + package.tgz + scripts + conf + ui + icons）
├── build-all.sh        # 交叉编译 x64/arm64 二进制 + 打包
├── scripts/            # service-setup / start-stop-status / 安装器 / 生命周期钩子
├── conf/               # privilege / resource
├── config/iptvlive.env# 默认配置（安装时同步到 var/config）
├── ui/                 # DSM 应用入口 + 图标
├── icons/              # 套件中心图标
└── WIZARD_UIFILES/     # 卸载向导
```

> 图标为占位，可替换 `ui/images/*` 与 `icons/*` 同名文件。


## 持久化订阅源目录

把 `.m3u`/`.m3u8` 文件放进订阅源目录（Docker 默认 `./data/playlists/`，群晖默认套件 var 目录 `playlists/`，可用 `PLAYLIST_DIR` 环境变量改），自动加载为内置源，文件名即源名，放新文件/改文件不用重启。

## 内置源可信规则

内置源可信规则：源地址本身在内网（私有 IP/容器名/.local 等）时整链可信，分片/台标可跨内网主机；源地址是公网（第三方源）时逐播放链接判断，公网分片/台标异主机照常放行，混入的内网链接（频道/分片/KEY/台标/重定向）一律拦截，防止第三方源借 NAS 访问内网；持久化目录自有文件整表可信。
