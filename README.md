# IPTV Live

基于 Go 代理 + hls.js 的 IPTV 网页播放器，打开即看，无需登录。Docker 一键部署。

## 功能

- 解析并播放 M3U/M3U8 播放列表（内置列表通过 `PLAYLISTS` 环境变量配置，Docker 镜像与群晖 SPK 默认内置咪咕源 `migu://`）
- 内置咪咕源：服务端动态取流，默认高清 720p、失败自动降标清（需境内出口 IP）
- 版本号显示：后端启动日志与前端左上角标题旁显示当前版本
- 内置 CORS 代理服务器，解决浏览器跨域限制
- 自动重写 M3U8 中的媒体段、子播放列表、密钥 URI，全部改写为 `/stream` 加密代理地址（真实源地址不下发前端）
- 支持 Range 请求透传（视频 seek）
- 频道搜索、分组筛选、频道 logo 显示
- 支持自定义播放列表 URL 和本地文件上传
- 记住上次使用的播放列表 URL（localStorage）
- 多播放列表支持：侧边栏显示当前播放列表名称，频道计数区实时体现（列表名 · 共 X / Y 个频道）
- 自建直播控制条：播放/暂停按钮、静音/音量调节、LIVE 徽章、画面比例切换（适应/铺满/拉伸）、全屏，鼠标移出自动隐藏
- 代理增强：自动跟随重定向（最多5次）、按目标同域改写 Referer 规避防盗链（不转发客户端 Cookie）、支持自签名 HTTPS 证书、60秒超时、非 UTF-8 编码容错
- 多线路聚合：同一频道有多个播放源时合并为一个频道（列表显示「N线路」），底部控制条 LIVE 后下拉切换线路；某线路致命失败时自动切到下一条未尝试的线路
- 流地址加密：M3U8 中的子列表/分片/密钥地址经 AES-256-GCM 加密后以 `/stream?s=<密文>` 下发，前端不接触真实源地址
- 安全加固：SSRF 防护（默认拦截内网/保留地址与云元数据）、上游内容类型与响应头白名单（阻断反射 XSS 与响应头注入）、对外错误信息脱敏（细节写后端日志）
- 上游 User-Agent 可配置：默认使用 APTV 播放器真实 UA（`AptvPlayer/1.5.13`，部分直播源仅放行 APTV），可通过环境变量 `UPSTREAM_UA` 覆盖（如源要求 `okhttp`/`OTT`/`iPhone` 等）
- 深色主题，响应式布局，移动端适配（侧边栏覆盖式布局、小屏自动收起）

## 快速开始

默认端口 19890，启动后浏览器访问 http://localhost:19890 即可观看。

本项目通过 Docker 部署，见下方 [Docker](#docker) 章节。

## Docker

### 本地构建运行

```bash
docker build -t iptvlive -f docker/Dockerfile .
docker run -d -p 19890:19890 iptvlive
```

### 从 Release 下载镜像运行

1. 进入仓库 **Releases** 页面，按设备架构下载对应 tar 文件（如 `iptv-live_docker_x86_x64_v1.0.0.tar` / `iptv-live_docker_arm64_v1.0.0.tar`，无需登录 GitHub）
2. 加载并运行：

```bash
docker load -i iptv-live_docker_x86_x64_v1.0.0.tar
docker run -d -p 19890:19890 iptvlive:latest
```

启动后访问 http://localhost:19890 即可观看。

自定义端口（容器内 `PORT` 环境变量）：

```bash
docker run -d -p 3000:3000 -e PORT=3000 iptvlive:latest
```

> 推送 `v*` 标签，或 push 到 main/master 且 commit message 含 `v*.*.*` 格式版本号时，GitHub Actions 会自动构建 `linux/amd64` + `linux/arm64` Docker 镜像并发布到 GitHub Release（不推送任何镜像仓库）；普通 push 不含版本号时仅构建不发布。

### 群晖 Compose 部署

适用于群晖 NAS（DSM 7.2+，Container Manager）用户，通过「项目」功能以 Compose 方式部署。

**前置：导入镜像**

先从仓库 **Releases** 页面下载对应架构的 tar 文件，再通过以下任一方式导入镜像：

- **图形界面**：Container Manager → 映像 → 导入 → 选择下载的 tar 文件
- **SSH 命令行**：`docker load -i iptv-live_docker_x86_x64_v1.0.0.tar`

**方式一：Container Manager 图形界面**

1. 打开 Container Manager → 项目 → 新增
2. 填写项目名称（如 `iptvlive`），路径保持默认
3. 在「创建」步骤选择「粘贴 docker-compose.yml 内容」，粘贴下方完整内容
4. 点击「下一步」→「完成」，容器将自动创建并启动

**方式二：SSH 命令行**

将 [docker-compose.yml](docker/docker-compose.yml) 上传到 NAS 任意目录（如 `/volume1/docker/iptvlive/`），在该目录执行：

```bash
docker compose up -d
```

**docker-compose.yml 完整内容**

```yaml
version: "3.8"

services:
  iptvlive:
    image: iptvlive:latest          # 本地导入的镜像名，无需从远程仓库拉取
    container_name: iptvlive
    ports:
      - "19890:19890"                  # 左侧为 NAS 访问端口，可按需修改
    environment:
      # 内置播放列表（JSON 数组，每项含 name 和 url）
      PLAYLISTS: '[{"name":"咪咕","url":"migu://"},{"name":"IPTV-Global","url":"https://iptv-org.github.io/iptv/index.m3u"},{"name":"CCTV","url":"https://example.com/cctv.m3u"},{"name":"港澳台","url":"https://example.com/hk-mo-tw.m3u"}]'
      # PORT: "19890"                 # 容器内端口，默认 19890；修改时需同步端口映射右侧
      # 放行内网/保留地址（关闭 SSRF 防护），默认 false；代理同网段 NAS 直播源时设为 true
      # ALLOW_PRIVATE_TARGETS: "192.168.1.10:8080"  # 内网源白名单 IP/CIDR[:端口]，逗号分隔
      # 上游 TLS 证书校验，默认 true 跳过校验（兼容自签名源）；设 false 开启严格校验
      # UPSTREAM_TLS_SKIP_VERIFY: "true"
      # 上游 User-Agent，默认 APTV 真实 UA（AptvPlayer/1.5.13）；如需伪装其它播放器可覆盖
      # UPSTREAM_UA: "AptvPlayer/1.5.13"
      # 日志级别：debug / info / warn / error / off（越大越安静），默认 info（不打印逐请求日志）
      # LOG_LEVEL: "info"
      # LOAD_PASSWORD: "your-password"   # 资源加载密码（可选），留空不校验
      # ACCESS_PASSWORD: "your-password" # 整站访问密码（可选），留空不校验
    restart: unless-stopped
    network_mode: bridge             # 网络模式：bridge（桥接），容器通过端口映射对外提供服务
```

**PLAYLISTS 格式说明**

`PLAYLISTS` 为 JSON 数组格式，每项包含：

- `name`：播放列表显示名称（侧边栏按钮文字）
- `url`：M3U/M3U8 播放列表地址；填 `migu://` 启用内置咪咕源（服务端动态取流，默认高清 720p、失败自动降标清，频道表/取流带缓存与失败冷却；需境内出口 IP，境外会被咪咕版权区域拦截）。可选环境变量：`MIGU_USER_ID`/`MIGU_TOKEN`（网页端登录咪咕获取，配了按登录态取流）、`MIGU_RATE_TYPE`（2=标清 3=720p 默认 4=蓝光 7=原画 9=4K，4 以上需 VIP）、`MIGU_ENABLE_H265`（默认 false，浏览器兼容）、`MIGU_REFRESH_TOKEN`（默认 true，每 30 天刷新 token）

注意事项：

- YAML 中 JSON 字符串需用**单引号**包裹，内部双引号无需转义
- `PLAYLISTS` 控制侧边栏内置列表按钮；Docker 镜像与群晖 SPK 默认值为咪咕源 `[{"name":"咪咕","url":"migu://"}]`，自行设置则整体覆盖
- 格式非法时不会导致服务崩溃，仅在日志输出警告并忽略
- 启动后访问 `http://<NAS-IP>:19890` 即可观看

### 配置内置播放列表

通过 `PLAYLISTS` 环境变量可预置多个播放列表，页面侧边栏会显示「内置播放列表」按钮区，点击即可快速切换。

`PLAYLISTS` 为 JSON 数组格式，每项包含 `name`（显示名称）和 `url`（M3U 地址）：

```bash
docker run -d -p 19890:19890 \
  -e PLAYLISTS='[{"name":"IPTV-Global","url":"https://iptv-org.github.io/iptv/index.m3u"},{"name":"CCTV","url":"https://example.com/cctv.m3u"},{"name":"港澳台","url":"https://example.com/hk-mo-tw.m3u"}]' \
  iptvlive:latest
```

Windows 命令行下引号转义较繁琐，推荐使用 `--env-file`。创建 `playlist.env` 文件：

```ini
PLAYLISTS=[{"name":"CCTV","url":"https://example.com/cctv.m3u"},{"name":"港澳台","url":"https://example.com/hk-mo-tw.m3u"}]
```

```bash
docker run -d -p 19890:19890 --env-file playlist.env iptvlive:latest
```

说明：

- `PLAYLISTS` 控制侧边栏内置列表按钮；Docker 镜像与群晖 SPK 默认值为咪咕源 `[{"name":"咪咕","url":"migu://"}]`，自行设置则整体覆盖
- `PLAYLISTS` 格式非法时不会导致服务崩溃，仅在日志输出警告并忽略
- 加载优先级：上次使用的 URL（localStorage） > 内置列表第一项；都未设置则输入框留空，手动输入即可

## 环境变量

所有可用环境变量（留空/未设置时使用默认值；可选空值项在群晖等不允许空值的界面填 `-`，等同未设置）：

| 变量 | 说明 | 默认值 | 示例 |
|---|---|---|---|
| `PLAYLISTS` | 内置播放列表（JSON 数组，每项含 `name`/`url`） | `[{"name":"咪咕","url":"migu://"}]`（Docker/SPK） | `-e PLAYLISTS='[{"name":"CCTV","url":"https://example.com/cctv.m3u"}]'` |
| `PORT` | 容器内监听端口（需与端口映射右侧一致） | `19890` | `-e PORT=3000` |
| `UPSTREAM_UA` | 上游请求的 User-Agent；留空则用 APTV 真实 UA | `AptvPlayer/1.5.13` | `-e UPSTREAM_UA="iPhone"` |
| `ALLOW_PRIVATE_TARGETS` | 内网目标白名单，逗号分隔，每项 IP 或 CIDR 可带端口（如 `192.168.1.10:8080,192.168.1.0/24:554`）；回环/链路本地/元数据段永不放行 | 空（`-`） | `-e ALLOW_PRIVATE_TARGETS=192.168.1.10:8080` |
| `ALLOW_PRIVATE_NETWORK` | 放行全部内网/保留地址（关闭 SSRF 防护，不推荐；回环/链路本地/元数据段仍拦截） | `false` | `-e ALLOW_PRIVATE_NETWORK=true` |
| `UPSTREAM_TLS_SKIP_VERIFY` | 是否跳过上游 TLS 证书校验（兼容自签名源） | `true` | `-e UPSTREAM_TLS_SKIP_VERIFY=false` |
| `LOG_LEVEL` | 后端日志级别（越大越安静）：debug/info/warn/error/off | `info` | `-e LOG_LEVEL=warn` |
| `PLAYLIST_DIR` | 持久化订阅源目录，`.m3u`/`.m3u8` 自动加载为内置源 | `/data/playlists` | `-e PLAYLIST_DIR=/data/playlists` |
| `MIGU_USER_ID` | 咪咕账号（可选，登录态取流） | 空（`-`） | `-e MIGU_USER_ID=123456` |
| `MIGU_TOKEN` | 咪咕 Token（可选） | 空（`-`） | `-e MIGU_TOKEN=xxxx` |
| `MIGU_RATE_TYPE` | 咪咕画质：2=标清 3=720p 4=蓝光 7=原画 9=4K（4 以上需 VIP），失败自动降档 | `3` | `-e MIGU_RATE_TYPE=2` |
| `MIGU_ENABLE_H265` | 咪咕 H.265（桌面浏览器多不能播） | `false` | `-e MIGU_ENABLE_H265=true` |
| `MIGU_REFRESH_TOKEN` | 咪咕 token 每 30 天自动刷新 | `true` | `-e MIGU_REFRESH_TOKEN=false` |
| `ACCESS_PASSWORD` | 整站访问密码：设置后打开页面先输密码，未解锁所有接口不可用；留空/`-` 不校验 | 空（`-`） | `-e ACCESS_PASSWORD=123456` |
| `LOAD_PASSWORD` | 资源加载密码：仅对“网页输入的自定义源”和“本地文件上传”生效，预置(内置)源无需密码；留空/`-` 不校验。用于防止代理被滥用 | 空（`-`） | `-e LOAD_PASSWORD=your-pass` |

> 说明：`UPSTREAM_UA` 不设置时默认使用 APTV 播放器真实 UA `AptvPlayer/1.5.13`（部分直播源仅放行 APTV）；若某些源要求 `okhttp`/`OTT`/`iPhone` 等，用该变量覆盖即可。

## 使用方法

1. 页面打开后自动加载上次使用的播放列表或内置列表第一项（若有）；否则输入框留空，手动输入 M3U 地址
2. 左侧侧边栏可输入其他 M3U 播放列表 URL，点击「加载」
3. 也可点击「上传本地播放列表」选择 `.m3u` / `.m3u8` 文件
4. 使用搜索框按频道名过滤，下拉框按分组筛选
5. 点击频道即可播放

## 群晖 DSM7 套件（SPK）

仓库内置 `dsm7/` 可将本程序打包为群晖 DSM7 套件；CI（`.github/workflows/docker-build.yml` 的 `build-spk` 作业）在检测到版本时随 Docker 镜像一起发布 x64/arm64 两种 SPK。

- 本地构建：`./dsm7/build-all.sh . 1.5.13`（产物在 `dsm7/*.spk`）
- 安装：DSM 套件中心 → 手动安装 → 上传对应架构 SPK，访问 `http://<NAS-IP>:19890`
- 配置：`/var/packages/iptvlive/var/config/iptvlive.env`（安装向导源1 默认咪咕源 `migu://`，env 模板默认同）
- 详见 [dsm7/README.md](dsm7/README.md)

## 技术栈

- **后端**：Go 标准库（net/http / net/url / crypto/tls / crypto/aes / embed），零外部依赖，经 go:embed 将静态资源编译进二进制，Docker 镜像基于 scratch 最小化
- **前端**：单文件 HTML + 内联 CSS/JS，[hls.js](https://github.com/video-dev/hls.js/)（本地引入）；自建直播控制条（播放/暂停、音量、画面比例、全屏），无第三方 UI 库
- **代理端点**：`/playlist?id=<n>`（按 id 代理内置列表）、`/proxy?url=<encodeURIComponent(目标URL)>`（通用代理）、`/stream?s=<AES密文>`（重写后下发的加密流地址，后端解密后代理）；`/config` 返回内置列表 `{id,name}`（不含 url），`/specs?s=<分片AES密文>` 后端 Range 拉分片头部解析 TS 播放规格（编码/profile/帧率/音频，移动端规格行用，起播后延迟异步探测不影响播放），`/health` 健康检查
  - 自动跟随 301/302/303/307/308 重定向（最多 5 次跳转，支持相对路径 Location）
  - 按目标同域改写 Referer 规避防盗链 403；不再转发客户端 Cookie
  - SSRF 防护：连接前校验目标 IP，默认拦截内网/保留地址与云元数据；内网源用 `ALLOW_PRIVATE_TARGETS` 白名单（IP/CIDR+端口）放行，服务端配置的内置源（`PLAYLISTS`）内置源可信规则：源地址本身在内网（私有 IP/容器名/.local 等）时整链可信，分片/台标可跨内网主机；源地址是公网（第三方源）时逐播放链接判断，公网分片/台标异主机照常放行，混入的内网链接（频道/分片/KEY/台标/重定向）一律拦截，防止第三方源借 NAS 访问内网；持久化目录自有文件整表可信，回环/链路本地/元数据段永不放行
  - 响应安全：上游内容类型与响应头走白名单（非媒体类型降级为 `application/octet-stream`、仅透传安全响应头），并附加 CSP/`X-Content-Type-Options: nosniff`
  - 对外错误信息脱敏：仅返回通用文案，详细原因（含 dial 错误等）写入后端日志（受 `LOG_LEVEL` 控制）
  - HTTPS 放宽证书校验（`InsecureSkipVerify`，可用 `UPSTREAM_TLS_SKIP_VERIFY=false` 开启严格校验），兼容自签名证书源
  - 连接超时 60 秒，慢速源友好；非 UTF-8 编码的 M3U8 检测到乱码时透传原始内容
- **静态资源**：经 go:embed 编译进二进制，运行时无需外部文件

## 项目结构

```
├── frontend/            # 前端整体
│   ├── player.html      # 播放页面
│   ├── css/player.css   # 样式
│   ├── js/hls.min.js    # 本地 hls.js 库
│   ├── img/favicon.ico  # 网站图标
│   └── embed.go         # go:embed 静态资源嵌入
├── backend/             # 后端整体（Go package main，按功能分文件）
│   ├── main.go          # 入口：配置、路由、静态文件服务
│   ├── proxy.go         # 代理/SSRF/登录令牌
│   ├── rewrite.go       # M3U8 重写
│   ├── migu.go          # 咪咕源
│   ├── specs.go         # 播放参数探测
│   ├── playlists_dir.go # 持久化订阅源目录
│   ├── crypto.go        # 流地址加解密
│   └── logger.go        # 日志
├── docker/              # Dockerfile + compose
├── dsm7/                # 群晖 SPK 打包
├── go.mod
├── README.md
└── LICENSE
```


## 持久化订阅源目录

把 `.m3u`/`.m3u8` 文件放进订阅源目录（Docker 默认 `./data/playlists/`，群晖默认套件 var 目录 `playlists/`，可用 `PLAYLIST_DIR` 环境变量改），自动加载为内置源，文件名即源名，放新文件/改文件不用重启。
