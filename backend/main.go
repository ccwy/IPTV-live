package main

import (
	"encoding/json"
	"iptv-live/frontend"
	"log"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// 配置常量
const (
	defaultPort = "19890"
)

// 版本号：构建时经 ldflags 注入（-X main.version=vX.Y），本地构建为 dev
var version = "dev"

// envOptional 可选环境变量：空或占位符 "-" 视为未设置（群晖创建容器不允许空值时填 -）
func envOptional(name string) string {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "-" {
		return ""
	}
	return v
}

// 播放列表项（/config 接口返回结构）
type playlistItem struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	File string `json:"-"` // 持久化目录订阅源文件路径（PLAYLIST_DIR），非空时读文件而非代理 URL
}

// MIME 类型表（静态文件服务）
var mimeTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".js":   "application/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".json": "application/json; charset=utf-8",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".svg":  "image/svg+xml",
	".ico":  "image/x-icon",
	".m3u":  "application/vnd.apple.mpegurl",
	".m3u8": "application/vnd.apple.mpegurl",
	".ts":   "video/mp2t",
	".flv":  "video/x-flv",
	".mp4":  "video/mp4",
	".txt":  "text/plain; charset=utf-8",
}

// 内置播放列表（环境变量 PLAYLISTS 解析结果，空数组保证 JSON 输出 []）
var builtinPlaylists = []playlistItem{}

// 加载内置播放列表：环境变量 PLAYLISTS，JSON 数组格式 [{"name":"名称","url":"M3U地址"}]
// 解析失败时仅输出警告并忽略，不影响服务启动；只保留 name/url 均为字符串的项
func loadPlaylists() {
	env := os.Getenv("PLAYLISTS")
	if env == "" {
		return
	}
	var raw any
	if err := json.Unmarshal([]byte(env), &raw); err != nil {
		logWarnf("PLAYLISTS 环境变量解析失败，已忽略: %v", err)
		return
	}
	arr, ok := raw.([]any)
	if !ok {
		logWarnf("PLAYLISTS 环境变量不是 JSON 数组，已忽略")
		return
	}
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, nameOk := m["name"].(string)
		url, urlOk := m["url"].(string)
		if nameOk && urlOk {
			builtinPlaylists = append(builtinPlaylists, playlistItem{Name: name, URL: url})
		}
	}
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = defaultPort
	}
	loadPlaylists()
	ensurePlaylistDir()
	initAesKey()

	http.HandleFunc("/", routeHandler)

	logInfof("IPTV Live %s 代理服务器已启动: http://localhost:%s", version, port)
	if len(builtinPlaylists) > 0 {
		logInfof("内置播放列表(PLAYLISTS): %d 个", len(builtinPlaylists))
	} else {
		logInfof("内置播放列表(PLAYLISTS): 未设置")
	}
	// 显式 http.Server：设置读取请求头/空闲超时，缓解 slowloris 等慢速连接攻击。
	// 不设 WriteTimeout：直播为长连接流式传输，写超时会中断正在播放的直播流。
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           nil,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

// 主请求路由
func routeHandler(w http.ResponseWriter, r *http.Request) {
	pathname := r.URL.Path

	// CORS 预检：任意路径返回 204 + CORS 头
	if r.Method == http.MethodOptions {
		setCorsHeaders(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if pathname == "/access" {
		handleAccess(w, r)
		return
	}
	if pathname != "/health" && !requireAccess(w, r) {
		return
	}
	if strings.HasPrefix(pathname, "/dash/") {
		handleDash(w, r)
		return
	}
	switch pathname {
	case "/stream":
		// 加密流代理：通过 AES 加密参数 s 传递目标 URL，真实地址不暴露给客户端
		handleStream(w, r)
	case "/logout":
		handleLogout(w, r)
	case "/login":
		// 用资源加载密码换取短期会话令牌（仅此处接收密码，且不回显、不写日志）
		handleLogin(w, r)
	case "/proxy":
		// 代理处理（通用代理，需显式传 url 参数）
		handleProxy(w, r)
	case "/specs":
		// 播放规格探测：传首分片 /stream?s= 令牌，后端 Range 拉头部解析 TS 返回编码等
		handleSpecs(w, r)
	case "/migu":
		// 咪咕内置源：频道表 / 取流代理（仅 PLAYLISTS 中 url="migu://" 时启用，未配置 404）
		if !miguEnabled() {
			http.NotFound(w, r)
			return
		}
		handleMigu(w, r)
	case "/playlist":
		// 内置播放列表代理：按 id 解析服务端配置的 URL，URL 不暴露给客户端
		handleBuiltinPlaylist(w, r)
	case "/rewrite":
		// 本地文件上传：把客户端提供的 m3u 内容重写为 /stream 加密令牌（需资源加载密码）
		handleRewrite(w, r)
	case "/config":
		// 返回播放列表信息，仅含 id 和 name，不含 url（防止源地址明文暴露）
		all := allBuiltinPlaylists()
		safePlaylists := make([]map[string]any, len(all))
		for i, p := range all {
			safePlaylists[i] = map[string]any{"id": i, "name": p.Name}
		}
		sendJSON(w, http.StatusOK, map[string]any{
			"playlists":    safePlaylists,
			"authRequired": loadPassword != "", // 是否启用了资源加载密码（决定前端是否显示密码框）
		})
	case "/health":
		// 健康检查端点（供外部探测，如编排平台或 docker healthcheck）
		setCorsHeaders(w)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	default:
		// 静态文件服务
		serveStatic(w, r, pathname)
	}
}

// 静态文件服务（资源已通过 go:embed 嵌入二进制）
func serveStatic(w http.ResponseWriter, r *http.Request, pathname string) {
	if pathname == "/" {
		pathname = "/player.html"
	}

	// 防止目录遍历：规范化路径，拒绝越界（embed.FS 本身亦无法越界，此处保持与原版一致返回 403）
	clean := path.Clean(pathname)
	if strings.HasPrefix(clean, "../") || clean == ".." {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("Forbidden"))
		return
	}
	clean = strings.TrimPrefix(clean, "/")

	data, err := frontend.StaticFS.ReadFile(clean)
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("404 Not Found"))
		return
	}

	if clean == "player.html" {
		data = []byte(strings.ReplaceAll(string(data), "__VERSION__", version))
	}

	ext := strings.ToLower(path.Ext(clean))
	mime := mimeTypes[ext]
	if mime == "" {
		mime = "application/octet-stream"
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", mime)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// 发送 JSON 响应（统一错误格式 {"error":"..."}，带 CORS 头）
func sendJSON(w http.ResponseWriter, status int, obj any) {
	// 响应头已写出则不再尝试写 JSON（与原版 headersSent 检查一致）
	if rec, ok := w.(*responseRecorder); ok && rec.wroteHeader {
		return
	}
	body, err := json.Marshal(obj)
	if err != nil {
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// 设置 CORS 响应头
func setCorsHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "*")
	h.Set("X-Content-Type-Options", "nosniff")
}
