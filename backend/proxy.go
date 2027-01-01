package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// 环境变量布尔值读取（解析失败返回默认值）
func envBool(key string, def bool) bool {
	if v, err := strconv.ParseBool(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

// SSRF 防护开关：默认禁止代理访问内网/保留地址段；
// 需代理局域网直播源时，可设环境变量 ALLOW_PRIVATE_NETWORK=true 放开
var allowPrivateNetwork = envBool("ALLOW_PRIVATE_NETWORK", false)

// 内网目标白名单：环境变量 ALLOW_PRIVATE_TARGETS，逗号分隔，每项为 IP 或 CIDR，可带端口。
// 例：192.168.1.10:8080,192.168.1.0/24:554,10.0.0.5（不带端口=任意端口）。
// 仅白名单内的内网目标放行；回环/链路本地/元数据段永远拦截，白名单写了也不生效。
type privateTarget struct {
	net  *net.IPNet
	port string
}

var privateTargets = parsePrivateTargets(envOptional("ALLOW_PRIVATE_TARGETS"))

func parsePrivateTargets(env string) []privateTarget {
	var out []privateTarget
	for _, item := range strings.Split(env, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		host, port := item, ""
		if h, p, err := net.SplitHostPort(item); err == nil {
			host, port = h, p
		} else if i := strings.LastIndex(item, ":"); i > 0 && !strings.Contains(item[i+1:], "/") {
			// CIDR:端口 形式，如 192.168.1.0/24:554
			if _, err := strconv.Atoi(item[i+1:]); err == nil {
				host, port = item[:i], item[i+1:]
			}
		}
		var ipnet *net.IPNet
		if _, n, err := net.ParseCIDR(host); err == nil {
			ipnet = n
		} else if ip := net.ParseIP(host); ip != nil {
			bits := 128
			if ip.To4() != nil {
				bits = 32
			}
			ipnet = &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}
		} else {
			logWarnf("ALLOW_PRIVATE_TARGETS 项无效已忽略: %s", item)
			continue
		}
		out = append(out, privateTarget{net: ipnet, port: port})
	}
	return out
}

func privateTargetAllowed(ip net.IP, port string) bool {
	for _, t := range privateTargets {
		if t.net.Contains(ip) && (t.port == "" || t.port == port) {
			return true
		}
	}
	return false
}

// 可信源标记：按播放链接逐条判断——链接与配置源同主机才可信（允许内网目标，
// 仍拦截回环/链路本地/元数据段）；异主机内网链接不继承可信，防第三方源混入内网地址。
// ctx 值存可信范围："*"=整链可信（源本身在内网，分片可跨内网主机）；
// 主机名=仅同主机可信（公网第三方源逐链接判断）；空串=不可信。
type trustedSourceKey struct{}

func withTrustedSource(ctx context.Context, host string) context.Context {
	return context.WithValue(ctx, trustedSourceKey{}, host)
}

func trustedHost(ctx context.Context) string {
	v, _ := ctx.Value(trustedSourceKey{}).(string)
	return v
}

func isTrustedSource(ctx context.Context) bool {
	return trustedHost(ctx) != ""
}

func urlHost(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return ""
}

// isIntranetHost 判断配置源主机是否在内网：私有 IP、无点容器名、.local/.lan 等内网后缀。
// 内网源整链可信（分片跨内网主机是必然形态）；公网源只同主机可信。
func isIntranetHost(host string) bool {
	h := host
	if hp, _, err := net.SplitHostPort(host); err == nil {
		h = hp
	}
	h = strings.Trim(h, "[]")
	if ip := net.ParseIP(h); ip != nil {
		return isBlockedIP(ip)
	}
	lh := strings.ToLower(h)
	if !strings.Contains(lh, ".") {
		return true // 容器名/单标签主机名只可能在内网解析
	}
	for _, suf := range []string{".local", ".lan", ".home", ".internal", ".intranet"} {
		if strings.HasSuffix(lh, suf) {
			return true
		}
	}
	return false
}

// trustedScopeForSource 按配置源地址决定可信范围
func trustedScopeForSource(rawURL string) string {
	host := urlHost(rawURL)
	if host == "" {
		return ""
	}
	if isIntranetHost(host) {
		return "*"
	}
	return host
}

// 上游 TLS 证书校验开关：默认跳过校验（部分小众直播源使用自签名证书）；
// 设环境变量 UPSTREAM_TLS_SKIP_VERIFY=false 可开启严格证书校验
var upstreamInsecureSkipVerify = envBool("UPSTREAM_TLS_SKIP_VERIFY", true)

// 上游请求 User-Agent：默认使用 APTV 播放器真实 UA（AptvPlayer/1.5.13；
// 官方 APTV 列表即以此为 http-user-agent，部分直播源仅放行 APTV）。
// 可通过环境变量 UPSTREAM_UA 覆盖；留空则回退到 APTV 默认 UA。
const defaultUpstreamUA = "AptvPlayer/1.5.13"

var upstreamUserAgent = func() string {
	if v := strings.TrimSpace(os.Getenv("UPSTREAM_UA")); v != "" {
		return v
	}
	return defaultUpstreamUA
}()

// 资源加载密码仅存于服务端，绝不回传前端。设置后，加载播放列表/添加源需先 POST /login 用密码
// 换取短期会话令牌（token），后续请求携带令牌即可；令牌非密码、可过期，泄露危害有限。
// 为空则不校验。密码经环境变量 LOAD_PASSWORD 设置。
var loadPassword = envOptional("LOAD_PASSWORD")

const sessionTTL = 24 * time.Hour

var (
	sessionMu sync.Mutex
	sessions  = map[string]time.Time{} // token -> 过期时间
)

func sessionValid(tok string) bool {
	if tok == "" {
		return false
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	exp, ok := sessions[tok]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(sessions, tok)
		return false
	}
	return true
}

func revokeSession(tok string) {
	if tok == "" {
		return
	}
	sessionMu.Lock()
	delete(sessions, tok)
	sessionMu.Unlock()
}

// handleLogout 会话级令牌注销：页面关闭时前端 sendBeacon 调用，令牌立即失效。
func handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	tok := body.Token
	if tok == "" {
		tok = r.Header.Get("X-Access-Token")
	}
	revokeSession(tok)
	sendJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func addSession() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	tok := hex.EncodeToString(b)
	sessionMu.Lock()
	sessions[tok] = time.Now().Add(sessionTTL)
	sessionMu.Unlock()
	return tok
}

// ===== /login 防爆破：全局滑动窗口 =====
// 采用进程级全局计数（不依赖客户端 IP，无法靠伪造 X-Forwarded-For 绕过）。
// 规则：10 分钟内累计输错达 10 次 → 锁定 10 分钟，期间任何登录尝试（含正确密码）一律拒绝；
// 成功登录清零。权衡：全局锁定意味着恶意试探也可能短时锁定所有人，对个人服务可接受。
const (
	loginMaxFailures  = 10
	loginFailWindow   = 10 * time.Minute
	loginLockDuration = 10 * time.Minute
)

var (
	loginMu          sync.Mutex
	loginFailures    int
	loginWindowStart time.Time
	loginLockedUntil time.Time
)

func loginLockRemaining() time.Duration {
	loginMu.Lock()
	defer loginMu.Unlock()
	if time.Now().Before(loginLockedUntil) {
		return time.Until(loginLockedUntil)
	}
	return 0
}

func loginRecordFailure() {
	loginMu.Lock()
	defer loginMu.Unlock()
	now := time.Now()
	if loginWindowStart.IsZero() || now.Sub(loginWindowStart) > loginFailWindow {
		loginWindowStart = now
		loginFailures = 0
	}
	loginFailures++
	if loginFailures >= loginMaxFailures {
		loginLockedUntil = now.Add(loginLockDuration)
		loginFailures = 0
		loginWindowStart = time.Time{}
	}
}

func loginReset() {
	loginMu.Lock()
	defer loginMu.Unlock()
	loginFailures = 0
	loginWindowStart = time.Time{}
}

// checkAccess 校验会话令牌（用于 /proxy、/playlist、/rewrite）。loadPassword 为空表示未启用。
func checkAccess(w http.ResponseWriter, r *http.Request) bool {
	if loadPassword == "" {
		return true
	}
	if sessionValid(r.Header.Get("X-Access-Token")) {
		return true
	}
	sendJSON(w, http.StatusUnauthorized, map[string]string{
		"error": "需要资源加载密码：请先在页面侧栏输入密码并验证",
	})
	return false
}

// handleLogin 用资源加载密码换取会话令牌。密码只在此接口出现一次（建议经 HTTPS），且不写日志。
func handleLogin(w http.ResponseWriter, r *http.Request) {
	rec := &responseRecorder{ResponseWriter: w}
	if r.Method != http.MethodPost {
		rec.Header().Set("Allow", "POST")
		sendJSON(rec, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST 方法"})
		return
	}
	if loadPassword == "" {
		sendJSON(rec, http.StatusOK, map[string]any{"authRequired": false})
		return
	}
	// 锁定检查：锁定期间一律拒绝（含正确密码）
	if rem := loginLockRemaining(); rem > 0 {
		mins := int(rem.Minutes()) + 1
		rec.Header().Set("Retry-After", strconv.Itoa(int(rem.Seconds())))
		sendJSON(rec, http.StatusTooManyRequests, map[string]string{
			"error": fmt.Sprintf("密码错误次数过多，已锁定，请约 %d 分钟后再试", mins),
		})
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "请求格式错误"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.Password), []byte(loadPassword)) != 1 {
		time.Sleep(500 * time.Millisecond) // 减缓暴力猜测
		logWarnf("[LOGIN] 密码错误 client=%s", r.RemoteAddr)
		loginRecordFailure()
		if rem := loginLockRemaining(); rem > 0 {
			mins := int(rem.Minutes()) + 1
			rec.Header().Set("Retry-After", strconv.Itoa(int(rem.Seconds())))
			sendJSON(rec, http.StatusTooManyRequests, map[string]string{
				"error": fmt.Sprintf("错误次数达上限，已锁定，请约 %d 分钟后再试", mins),
			})
			return
		}
		sendJSON(rec, http.StatusUnauthorized, map[string]string{"error": "密码错误"})
		return
	}
	loginReset()
	tok := addSession()
	if tok == "" {
		sendJSON(rec, http.StatusInternalServerError, map[string]string{"error": "会话创建失败"})
		return
	}
	sendJSON(rec, http.StatusOK, map[string]any{"token": tok})
}

// m3u8 响应体最大字节数（防止恶意上游返回超大内容导致内存耗尽）
const maxM3U8Bytes = 10 * 1024 * 1024

// SSRF 拦截错误（连接内网/保留地址时返回）
var errSSRFBlocked = errors.New("target address is in a blocked private/reserved network range")

// 允许从上游透传给客户端的安全响应头【白名单】。
// 只放行媒体分发/断点续传所需的最小集合；其余响应头一律丢弃——
// 从而阻断 Set-Cookie、Content-Disposition、Content-Security-Policy、Refresh、Link、
// Set-Cookie、X-* 等被上游注入或干扰本站的问题（白名单而非黑名单，未知头默认不放行）。
var forwardResponseHeaders = map[string]bool{
	"content-length": true,
	"content-range":  true,
	"accept-ranges":  true,
	"cache-control":  true,
	"expires":        true,
	"last-modified":  true,
	"etag":           true,
}

// 本机地址匹配（referer 改写判断用）
var (
	reLocal192 = regexp.MustCompile(`^192\.168\.`)
	reLocal10  = regexp.MustCompile(`^10\.`)
	reLocal172 = regexp.MustCompile(`^172\.(1[6-9]|2\d|3[01])\.`)
)

// 上游请求客户端：禁用自动重定向（需按目标重建头并限制 5 次，故手动跟随）
var upstreamClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Transport: &http.Transport{
		// 连接与响应头等待超时 60s（慢速源容易超时）；流式 body 读取不受总时长限制
		DialContext: (&net.Dialer{
			Timeout:        60 * time.Second,
			KeepAlive:      30 * time.Second,
			ControlContext: dialControl, // SSRF 防护：连接前校验目标 IP
		}).DialContext,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: upstreamInsecureSkipVerify}, // 放宽自签名证书校验，部分小众源自签名
		TLSHandshakeTimeout:   60 * time.Second,                                            // 与连接超时一致，避免 TLS 握手阶段过早超时
		ResponseHeaderTimeout: 60 * time.Second,
		DisableCompression:    true, // 请求已显式 Accept-Encoding: identity，禁止自动解压干扰头透传
		// 连接池扩容：hls.js 并发拉取分片时复用空闲连接，避免频繁重建连接造成交付抖动
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 20,
		IdleConnTimeout:     90 * time.Second,
		// 启用 HTTP/2 多路复用：https 上游所有分片请求共享单连接，避免每分片新建 TCP/TLS 连接的冷启动延迟与并发抖动
		ForceAttemptHTTP2: true,
	},
}

// 响应记录器：跟踪响应头是否已写出（sendJSON 防重复写，等价原版 headersSent 检查）
type responseRecorder struct {
	http.ResponseWriter
	wroteHeader bool
}

func (r *responseRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseRecorder) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}

// Flush 转发至底层 writer（若支持），保证流式转发的实时性（直播无限流场景降低缓冲延迟）
func (r *responseRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// ===== /playlist 响应缓存：缓解对上游的重复拉取（放大攻击），仅缓存成功(200)的最终响应 =====
const playlistCacheTTL = 5 * time.Second

type playlistCacheEntry struct {
	header  http.Header
	body    []byte
	status  int
	expires time.Time
}

var (
	playlistCacheMu sync.Mutex
	playlistCache   = map[int]playlistCacheEntry{}
)

// captureWriter 捕获代理输出（头+状态+体），用于在返回客户端前缓存成功的播放列表
type captureWriter struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func newCaptureWriter() *captureWriter { return &captureWriter{header: http.Header{}} }

func (c *captureWriter) Header() http.Header { return c.header }

func (c *captureWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
}

func (c *captureWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.buf.Write(b)
}

// Flush 满足 http.Flusher（播放列表为小文件，不做流式，缓存后一次性回写）
func (c *captureWriter) Flush() {}

// 代理请求处理（通用代理，客户端通过 url 参数指定目标）
func handleProxy(w http.ResponseWriter, r *http.Request) {
	rec := &responseRecorder{ResponseWriter: w}

	if !checkAccess(rec, r) {
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		rec.Header().Set("Allow", "GET, HEAD")
		logWarnf("[PROXY] 405 方法不允许 /proxy method=%s", r.Method)
		sendJSON(rec, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET/HEAD 方法"})
		return
	}

	targetUrlStr := r.URL.Query().Get("url")
	if targetUrlStr == "" {
		logWarnf("[PROXY] 400 缺少 url 参数 /proxy")
		sendJSON(rec, http.StatusBadRequest, map[string]string{
			"error": "缺少 url 参数。用法: /proxy?url=<encodeURIComponent(目标URL)>",
		})
		return
	}

	proxyByTargetUrl(rec, r, targetUrlStr)
}

// 本地文件重写：接收客户端上传的 m3u/m3u8 文本，重写其中的 URL 为 /stream 加密令牌后返回。
// 需通过资源加载密码校验；不含任何上游请求（只是文本变换），因此无 SSRF 风险。
func handleRewrite(w http.ResponseWriter, r *http.Request) {
	rec := &responseRecorder{ResponseWriter: w}

	if !checkAccess(rec, r) {
		return
	}
	if r.Method != http.MethodPost {
		rec.Header().Set("Allow", "POST")
		sendJSON(rec, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST 方法"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxM3U8Bytes+1))
	if err != nil {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "读取内容失败"})
		return
	}
	if len(body) > maxM3U8Bytes {
		sendJSON(rec, http.StatusRequestEntityTooLarge, map[string]string{"error": "内容过大，已拒绝处理"})
		return
	}
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	text := string(body)
	if !looksLikeM3U8(text) {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "内容不是有效的 m3u/m3u8 播放列表"})
		return
	}

	// 本地文件无来源 URL，base 传空；清单内一般为绝对 URL，可正常重写为 /stream 令牌
	rewritten := rewriteM3U8(text, "", "")

	setCorsHeaders(rec)
	rec.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	rec.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	rec.Header().Set("Content-Length", strconv.Itoa(len(rewritten)))
	rec.WriteHeader(http.StatusOK)
	_, _ = rec.Write([]byte(rewritten))
}

// 内置播放列表代理：通过 id 索引查找服务端配置的播放列表 URL，代理请求
// 客户端只需传 id 参数，真实 URL 永不离开服务端，防止源地址明文暴露
func handleBuiltinPlaylist(w http.ResponseWriter, r *http.Request) {
	rec := &responseRecorder{ResponseWriter: w}

	// 内置(预置)播放列表为公开内容，无需资源加载密码校验
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		rec.Header().Set("Allow", "GET, HEAD")
		logWarnf("[PROXY] 405 方法不允许 /playlist method=%s", r.Method)
		sendJSON(rec, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET/HEAD 方法"})
		return
	}

	idStr := r.URL.Query().Get("id")
	if idStr == "" {
		logWarnf("[PROXY] 400 缺少 id 参数 /playlist")
		sendJSON(rec, http.StatusBadRequest, map[string]string{
			"error": "缺少 id 参数。用法: /playlist?id=<内置播放列表索引>",
		})
		return
	}

	all := allBuiltinPlaylists()
	id, err := strconv.Atoi(idStr)
	if err != nil || id < 0 || id >= len(all) {
		logWarnf("[PROXY] 400 无效播放列表 id=%s", idStr)
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "无效的播放列表 id: " + idStr})
		return
	}

	// 持久化目录文件源：实时读文件重写（内置源可信语义），放新文件/改文件不用重启
	if all[id].File != "" {
		servePlaylistFile(rec, all[id].File)
		return
	}

	// 命中缓存直接返回（缓解对上游的重复拉取/放大攻击）
	playlistCacheMu.Lock()
	entry, ok := playlistCache[id]
	playlistCacheMu.Unlock()
	if ok && time.Now().Before(entry.expires) {
		entry.header.Del("Content-Length")
		for k, vs := range entry.header {
			for _, v := range vs {
				rec.Header().Add(k, v)
			}
		}
		rec.WriteHeader(entry.status)
		_, _ = rec.Write(entry.body)
		return
	}

	// 咪咕内置源：直接输出频道表（自带缓存，不走通用代理）
	if all[id].URL == "migu://" {
		handleMiguList(rec, r)
		return
	}

	// 未命中：经捕获器执行真实代理；成功(200)则缓存最终响应体
	cw := newCaptureWriter()
	innerRec := &responseRecorder{ResponseWriter: cw}
	proxyByTargetUrl(innerRec, r.WithContext(withTrustedSource(r.Context(), trustedScopeForSource(all[id].URL))), all[id].URL)

	status := cw.status
	if status == 0 {
		status = http.StatusOK
	}
	body := cw.buf.Bytes()
	if status == http.StatusOK {
		body = rewritePlaylistLogos(body, all[id].URL)
	}
	if status == http.StatusOK {
		hdr := make(http.Header, len(cw.header))
		for k, vs := range cw.header {
			hdr[k] = append([]string(nil), vs...)
		}
		playlistCacheMu.Lock()
		playlistCache[id] = playlistCacheEntry{
			header:  hdr,
			body:    append([]byte(nil), body...),
			status:  status,
			expires: time.Now().Add(playlistCacheTTL),
		}
		playlistCacheMu.Unlock()
	}

	// 回写客户端（台标改写改变了 body 长度，上游 Content-Length 必须去掉）
	cw.header.Del("Content-Length")
	for k, vs := range cw.header {
		for _, v := range vs {
			rec.Header().Add(k, v)
		}
	}
	rec.WriteHeader(status)
	_, _ = rec.Write(body)
}

// 代理核心逻辑：解析目标 URL 并转发请求（供 handleProxy 和 handleBuiltinPlaylist 共用）
// 加密流代理处理：客户端通过 s 参数传递 AES 加密的目标 URL
// 后端解密后代理请求，真实 URL 永不以明文出现在客户端请求中
func handleStream(w http.ResponseWriter, r *http.Request) {
	rec := &responseRecorder{ResponseWriter: w}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		rec.Header().Set("Allow", "GET, HEAD")
		logWarnf("[STREAM] 405 方法不允许 /stream method=%s", r.Method)
		sendJSON(rec, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET/HEAD 方法"})
		return
	}

	s := r.URL.Query().Get("s")
	if s == "" {
		logWarnf("[STREAM] 400 缺少 s 参数 /stream")
		sendJSON(rec, http.StatusBadRequest, map[string]string{
			"error": "缺少 s 参数",
		})
		return
	}

	targetUrlStr, err := decryptURL(s)
	if err != nil {
		logWarnf("[STREAM] 400 解密失败 err=%v", err)
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "无效的流参数"})
		return
	}

	if strings.HasPrefix(targetUrlStr, trustedAllTokenPrefix) {
		targetUrlStr = strings.TrimPrefix(targetUrlStr, trustedAllTokenPrefix)
		r = r.WithContext(withTrustedSource(r.Context(), "*")) // 内网源整链可信
	} else if strings.HasPrefix(targetUrlStr, trustedTokenPrefix) {
		targetUrlStr = strings.TrimPrefix(targetUrlStr, trustedTokenPrefix)
		// 令牌签发时已校验与源同主机；可信锁定为该链接自身主机，重定向异主机即失去可信
		r = r.WithContext(withTrustedSource(r.Context(), urlHost(targetUrlStr)))
	}
	logDebugf("[STREAM] 解密成功，代理请求 url=%s client=%s", targetUrlStr, r.RemoteAddr)
	proxyByTargetUrl(rec, r, targetUrlStr)
}

func proxyByTargetUrl(rec *responseRecorder, r *http.Request, targetUrlStr string) {
	proxyByTargetUrlClient(rec, r, targetUrlStr, upstreamClient)
}

func proxyByTargetUrlClient(rec *responseRecorder, r *http.Request, targetUrlStr string, client *http.Client) {
	target, err := url.Parse(targetUrlStr)
	if err != nil {
		logWarnf("[PROXY] 400 无效URL url=%s err=%v", targetUrlStr, err)
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "无效的URL: " + targetUrlStr})
		return
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "仅支持 http/https 协议"})
		return
	}

	// 构造基础转发头（含 referer/cookie），具体请求头在 fetchUpstream 中按目标重建
	baseHeaders := buildForwardHeaders(r)
	requestStart := time.Now()
	logDebugf("[PROXY] 请求开始 url=%s client=%s", targetUrlStr, r.RemoteAddr)
	fetchUpstreamClient(rec, r, targetUrlStr, 0, baseHeaders, client)
	logDebugf("[PROXY] 请求结束 url=%s 耗时=%s", targetUrlStr, time.Since(requestStart))
}

// 构造转发请求头：复制必要头（含 referer/cookie），User-Agent 默认用 APTV 真实 UA，可用 UPSTREAM_UA 覆盖
func buildForwardHeaders(r *http.Request) http.Header {
	forwardHeaders := http.Header{}
	// 不再透传客户端 Cookie，避免会话 Cookie 被转发到任意上游造成泄露
	for _, name := range []string{"Range", "Accept", "Accept-Language", "Referer"} {
		if v := r.Header.Get(name); v != "" {
			forwardHeaders.Set(name, v)
		}
	}
	// 上游 UA：默认 APTV 真实 UA（AptvPlayer/1.5.13），可用环境变量 UPSTREAM_UA 覆盖
	forwardHeaders.Set("User-Agent", upstreamUserAgent)
	return forwardHeaders
}

// 递归请求上游：跟随 301/302/303/307/308 重定向，最多 5 次
func fetchUpstreamClient(rec *responseRecorder, r *http.Request, targetUrlStr string, depth int, baseHeaders http.Header, client *http.Client) {
	if depth > 5 {
		logWarnf("[PROXY] 502 重定向次数过多(>5) url=%s", targetUrlStr)
		sendJSON(rec, http.StatusBadGateway, map[string]string{
			"error": "重定向次数过多",
			"url":   targetUrlStr,
		})
		return
	}

	target, err := url.Parse(targetUrlStr)
	if err == nil {
		if th := trustedHost(r.Context()); th != "" && th != "*" && !strings.EqualFold(target.Host, th) {
			// 重定向到异主机：失去可信，内网目标按普通源拦截（公网不受影响）
			r = r.WithContext(withTrustedSource(r.Context(), ""))
		}
	}
	if err != nil {
		logWarnf("[PROXY] 400 无效重定向URL url=%s err=%v", targetUrlStr, err)
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "无效的重定向URL: " + targetUrlStr})
		return
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		logWarnf("[PROXY] 400 重定向非http/https scheme=%s url=%s", target.Scheme, targetUrlStr)
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "重定向目标仅支持 http/https 协议"})
		return
	}

	// 每次请求基于当前目标重建头（host/referer 随重定向更新）
	forwardHeaders := baseHeaders.Clone()
	// referer 改写：无论前端来自什么域名（localhost 或公网部署），一律改写为目标源同域 referer，
	// 确保上游防盗链校验通过；代理的职责是隔离前端与上游，上游看到的永远是合法的同域请求
	forwardHeaders.Set("Referer", target.Scheme+"://"+target.Host+"/")
	forwardHeaders.Set("Accept-Encoding", "identity") // 避免目标返回压缩内容导致解码失败
	// m3u8/mpd 清单不透传 Range：iOS14 原生 HLS 带 Range: bytes=0-1 探测，
	// 上游回 206 只给 2 字节，清单被判无效 403。清单需完整拉取重写，Range 无意义
	lowerPath := strings.ToLower(target.Path)
	if strings.HasSuffix(lowerPath, ".m3u8") || strings.HasSuffix(lowerPath, ".m3u") || strings.HasSuffix(lowerPath, ".mpd") {
		forwardHeaders.Del("Range")
	}

	// 构造上游 GET 请求；context 绑定客户端连接，客户端断开时自动中止上游请求
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, targetUrlStr, nil)
	if err != nil {
		logWarnf("[PROXY] 400 请求构造失败 url=%s err=%v", targetUrlStr, err)
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "无效的请求URL: " + targetUrlStr})
		return
	}
	upReq.Header = forwardHeaders
	upReq.Host = target.Host // Host 头设为目标 host

	resp, err := client.Do(upReq)
	if err != nil {
		// 客户端已断开则不再写响应
		if r.Context().Err() != nil {
			logDebugf("[PROXY] 客户端已断开 url=%s err=%v", targetUrlStr, r.Context().Err())
			return
		}
		// SSRF 拦截：目标地址属于内网/保留地址段
		if errors.Is(err, errSSRFBlocked) {
			logWarnf("[SSRF] 403 拦截内网地址 url=%s", targetUrlStr)
			sendJSON(rec, http.StatusForbidden, map[string]string{
				"error": "目标地址属于内网或保留地址段，禁止代理访问（局域网源可把 IP:端口 加入 ALLOW_PRIVATE_TARGETS 白名单，或配置为内置源 PLAYLISTS）",
			})
			return
		}
		if isTimeoutErr(err) {
			logWarnf("[PROXY] 504 上游超时 url=%s err=%v", targetUrlStr, err)
			sendJSON(rec, http.StatusGatewayTimeout, map[string]string{
				"error": "连接目标服务器超时",
			})
		} else {
			logWarnf("[PROXY] 502 无法连接目标服务器 url=%s err=%v", targetUrlStr, err)
			sendJSON(rec, http.StatusBadGateway, map[string]string{
				"error": "无法连接目标服务器",
			})
		}
		return
	}

	// 跟随重定向：读取 Location 头拼接新地址后递归请求，最多 5 次（防死循环）
	if isRedirectStatus(resp.StatusCode) {
		location := resp.Header.Get("Location")
		_, _ = io.Copy(io.Discard, resp.Body) // 丢弃重定向响应体，不转发 body
		resp.Body.Close()
		if location == "" {
			logWarnf("[PROXY] 502 重定向缺少Location头 url=%s status=%d", targetUrlStr, resp.StatusCode)
			sendJSON(rec, http.StatusBadGateway, map[string]string{
				"error": "重定向响应缺少 Location 头",
				"url":   targetUrlStr,
			})
			return
		}
		nextUrl, err := resolveLocation(location, targetUrlStr)
		if err != nil {
			logWarnf("[PROXY] 502 无效重定向地址 location=%s base=%s err=%v", location, targetUrlStr, err)
			sendJSON(rec, http.StatusBadGateway, map[string]string{"error": "无效的重定向地址: " + location})
			return
		}
		fetchUpstreamClient(rec, r, nextUrl, depth+1, baseHeaders, client)
		return
	}

	logDebugf("[PROXY] 上游响应 status=%d content-type=%s host=%s path=%s range=%q content-range=%q content-length=%d", resp.StatusCode, resp.Header.Get("Content-Type"), target.Host, target.Path, r.Header.Get("Range"), resp.Header.Get("Content-Range"), resp.ContentLength)

	// 判断是否需要重写 m3u8 内容（Content-Type 或 URL 后缀）
	contentType := resp.Header.Get("Content-Type")
	urlPath := strings.ToLower(target.Path)
	if strings.HasSuffix(urlPath, ".mpd") || strings.Contains(contentType, "dash+xml") {
		handleMPDResponse(rec, resp, targetUrlStr)
	} else if isM3U8ContentType(contentType) || strings.HasSuffix(urlPath, ".m3u8") || strings.HasSuffix(urlPath, ".m3u") {
		handleM3U8Response(rec, r, resp, targetUrlStr, contentType, trustedHost(r.Context())) // 内部负责关闭 body
	} else if isAllowedStreamContent(contentType, urlPath) {
		streamResponse(rec, resp) // 视频分片/密钥，流式转发
	} else {
		resp.Body.Close()
		logWarnf("[PROXY] 403 内容类型不允许代理 content-type=%s url=%s", contentType, targetUrlStr)
		sendJSON(rec, http.StatusForbidden, map[string]string{
			"error": "目标内容类型不允许代理（仅支持直播流 m3u8/m3u 和视频分片 ts/m4s/key）",
		})
	}
}

// min 返回两个整数中的较小值
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// 判断是否重定向状态码
func isRedirectStatus(code int) bool {
	return code == 301 || code == 302 || code == 303 || code == 307 || code == 308
}

// 解析 Location（可为相对路径），基于当前目标 URL 拼接为绝对地址
func resolveLocation(location, base string) (string, error) {
	locURL, err := url.Parse(location)
	if err != nil {
		return "", err
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	return baseURL.ResolveReference(locURL).String(), nil
}

// 判断错误是否为超时（连接超时/响应头等待超时）
func isTimeoutErr(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return false
}

// 判断 host 是否本机地址（localhost/回环/内网网段）
func isLocalHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "0.0.0.0" || host == "::1" ||
		reLocal192.MatchString(host) || reLocal10.MatchString(host) || reLocal172.MatchString(host)
}

// 判断 IP 是否属于禁止代理访问的内网/保留地址段
func isBlockedIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 0.0.0.0/8（本网络段）
		if ip4[0] == 0 {
			return true
		}
		// 100.64.0.0/10（CGNAT，云厂商元数据服务常用，如阿里云 100.100.100.200）
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		// 192.0.0.0/24、192.0.2.0/24（TEST-NET）
		if ip4[0] == 192 && ip4[1] == 0 && (ip4[2] == 0 || ip4[2] == 2) {
			return true
		}
		// 192.88.99.0/24（6to4 中继任播，RFC 7526 已废弃）
		if ip4[0] == 192 && ip4[1] == 88 && ip4[2] == 99 {
			return true
		}
		// 198.18.0.0/15（基准测试）
		if ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19) {
			return true
		}
		// 198.51.100.0/24、203.0.113.0/24（TEST-NET-2/3）
		if ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100 {
			return true
		}
		if ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113 {
			return true
		}
		// 240.0.0.0/4（保留）与 255.255.255.255（广播）
		if ip4[0] >= 240 {
			return true
		}
	} else {
		// 6to4 隧道 2002::/16：第 2-5 字节为嵌入的 IPv4 地址，递归校验防止内网 IPv4 借道绕过
		// （如 2002:0a00:1:: 嵌入 10.0.0.1）
		if ip[0] == 0x20 && ip[1] == 0x02 {
			return isBlockedIP(net.IP(ip[2:6]))
		}
		// Teredo 隧道 2001:0000::/32：可经中继访问内网，直接拦截
		if ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x00 && ip[3] == 0x00 {
			return true
		}
		// 2001:db8::/32（文档示例）、2001:2::/48（基准测试）、2001:10::/28（ORCHID）
		if ip[0] == 0x20 && ip[1] == 0x01 {
			if ip[2] == 0x0d && ip[3] == 0xb8 {
				return true
			}
			if ip[2] == 0x00 && ip[3] == 0x02 {
				return true
			}
			if ip[2] == 0x00 && ip[3] >= 0x10 && ip[3] <= 0x1f {
				return true
			}
		}
		// 白名单兜底：仅放行 2000::/3 全球单播段，其余全部拦截。
		// 覆盖：::/96（IPv4-compatible，可表示内网 IPv4 如 ::10.0.0.1）、
		// 100::/64（discard）、fec0::/10（站点本地，已废弃）、
		// 64:ff9b::/96（NAT64，可嵌入 IPv4）、0000::/8、4000::/3 等全部保留/未分配段
		if (ip[0] & 0xe0) != 0x20 {
			return true
		}
	}
	return false
}

// 连接建立前校验目标 IP（DNS 解析后、TCP 连接前调用，可防 DNS rebinding）
// 永远拦截段：回环/未指定/链路本地（含云元数据 169.254.169.254）/组播/CGNAT/0.0.0.0/8，
// 白名单与可信源都不能放行。0/8 在 Linux 上视为本机（0.0.0.1 落到 localhost），
// 只拦 0.0.0.0 本身会被 0.0.0.1 绕过回环拦截，故整段永不放行。
func isAlwaysBlockedIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 0 {
			return true // 0.0.0.0/8（本网络段，Linux 视为本机）
		}
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true // CGNAT 100.64.0.0/10
		}
	}
	return false
}

func dialControl(ctx context.Context, network, address string, c syscall.RawConn) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("invalid IP address: %s", host)
	}
	if !isBlockedIP(ip) {
		return nil
	}
	if isAlwaysBlockedIP(ip) {
		return errSSRFBlocked
	}
	if allowPrivateNetwork || isTrustedSource(ctx) || privateTargetAllowed(ip, port) {
		return nil
	}
	return errSSRFBlocked
}

// 缓冲并重写 m3u8 响应
func handleM3U8Response(rec *responseRecorder, r *http.Request, resp *http.Response, baseUrl, contentType string, trusted string) {
	defer resp.Body.Close()

	rawBuf, err := io.ReadAll(io.LimitReader(resp.Body, maxM3U8Bytes+1))
	if err != nil {
		logWarnf("[M3U8] 502 读取响应体失败 url=%s err=%v", baseUrl, err)
		sendJSON(rec, http.StatusBadGateway, map[string]string{"error": "目标服务器响应错误"})
		return
	}
	if len(rawBuf) > maxM3U8Bytes {
		logWarnf("[M3U8] 502 响应体过大 url=%s size=%d max=%d", baseUrl, len(rawBuf), maxM3U8Bytes)
		sendJSON(rec, http.StatusBadGateway, map[string]string{"error": "目标 m3u8 响应体过大，已拒绝处理"})
		return
	}

	// 去除 UTF-8 BOM（\xEF\xBB\xBF）：部分 IPTV 源文件带 BOM，
	// 会导致首行 "#EXTM3U" 前多出 \uFEFF，strings.TrimSpace 不去除 BOM，
	// 进而使标签识别失败、首行被误当成 URL 行重写。统一在此剥离。
	rawBuf = bytes.TrimPrefix(rawBuf, []byte{0xEF, 0xBB, 0xBF})

	// 编码容错：UTF-8 无效说明源内容非 UTF-8。
	// 若前 7 字节为 #EXTM3U（ASCII），判定为非 UTF-8 编码的 m3u8，放弃重写直接透传原始字节（不重写比写坏好）；
	// 否则不是 m3u8 内容，拒绝代理，防止 /proxy 被滥用为开放代理。
	if !utf8.Valid(rawBuf) {
		if len(rawBuf) >= 7 && string(rawBuf[:7]) == "#EXTM3U" {
			setCorsHeaders(rec)
			// 白名单：非 UTF-8 的 m3u 一律按 mpegurl 输出，绝不复用上游 Content-Type（防 text/html 反射 XSS）
			rec.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			rec.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
			rec.Header().Set("Content-Length", strconv.Itoa(len(rawBuf)))
			rec.Header().Set("Cache-Control", "max-age=0, must-revalidate")
			rec.Header().Set("Pragma", "no-cache")
			rec.WriteHeader(status304to200(resp.StatusCode))
			_, _ = rec.Write(rawBuf)
			return
		}
		logWarnf("[M3U8] 403 内容非UTF-8且非m3u8 url=%s", baseUrl)
		sendJSON(rec, http.StatusForbidden, map[string]string{
			"error": "目标内容不是有效的 m3u8 播放列表，拒绝代理",
		})
		return
	}

	body := string(rawBuf)
	if !looksLikeM3U8(body) {
		logWarnf("[M3U8] 403 内容不像m3u8 url=%s head=%q", baseUrl, string(rawBuf[:min(len(rawBuf), 100)]))
		sendJSON(rec, http.StatusForbidden, map[string]string{
			"error": "目标内容不是有效的 m3u8 播放列表，拒绝代理",
		})
		return
	}
	body = rewriteM3U8(body, baseUrl, trusted)
	body = wrapHEVCMediaPlaylist(r.Context(), body, baseUrl, trusted)
	setCorsHeaders(rec)
	rec.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	rec.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	rec.Header().Set("Content-Length", strconv.Itoa(len(body)))
	// 禁用浏览器缓存：直播播放列表必须每次拉取最新版本，旧播放列表会导致播放跳帧
	rec.Header().Set("Cache-Control", "max-age=0, must-revalidate")
	rec.Header().Set("Pragma", "no-cache")
	rec.WriteHeader(status304to200(resp.StatusCode))
	_, _ = rec.Write([]byte(body))
}

// safeStreamContentType 计算对外安全的 Content-Type：仅保留媒体类类型，
// 其余（含 text/html 等可渲染类型）统一降级为 application/octet-stream，杜绝反射 XSS。
func safeStreamContentType(upstream string) string {
	if isMediaContentType(upstream) {
		return upstream // 命中媒体白名单才保留原始类型
	}
	return "application/octet-stream" // 其余一律降级，杜绝反射 XSS
}

// 流式转发非 m3u8 响应（视频段等大文件，支持 Range/seek）
func streamResponse(rec *responseRecorder, resp *http.Response) {
	defer resp.Body.Close()

	// 过滤目标响应头，移除干扰 CORS 的头（保留 Content-Length、Content-Range、Accept-Ranges 等）
	filtered := filterHeaders(resp.Header)
	setCorsHeaders(rec)
	for k, vs := range filtered {
		if strings.EqualFold(k, "Content-Type") {
			continue // Content-Type 统一由下方强制设置
		}
		for _, v := range vs {
			rec.Header().Add(k, v)
		}
	}
	// 强制安全 Content-Type + CSP：即使上游返回 HTML/JS 也不会在本站执行（纵深防御）
	rec.Header().Set("Content-Type", safeStreamContentType(resp.Header.Get("Content-Type")))
	rec.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	rec.WriteHeader(status304to200(resp.StatusCode))
	// 流式拷贝响应体并累积刷新，降低直播流缓冲延迟；客户端断开或上游读取错误时静默结束
	buf := make([]byte, 256*1024)
	pending := 0
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := rec.Write(buf[:n]); werr != nil {
				return
			}
			pending += n
			// 累积足够数据后再刷新，减少小包与 syscall 开销，同时保持流式实时性
			if pending >= 128*1024 {
				rec.Flush()
				pending = 0
			}
		}
		if readErr != nil {
			if pending > 0 {
				rec.Flush()
			}
			return
		}
	}
}

// filterHeaders 按【白名单】过滤上游响应头：仅保留 forwardResponseHeaders 中列出的安全头，
// 其余（Set-Cookie、Content-Disposition、CSP、Refresh、X-* 等）一律丢弃。
func filterHeaders(headers http.Header) http.Header {
	result := http.Header{}
	for k, vs := range headers {
		if !forwardResponseHeaders[strings.ToLower(k)] {
			continue
		}
		result[k] = vs
	}
	return result
}

// 状态码 304 转为 200（m3u8 缓冲路径：304 无 body，统一按 200 返回）
func status304to200(code int) int {
	if code == http.StatusNotModified {
		return http.StatusOK
	}
	return code
}

// rewritePlaylistLogos 把需要代理的内置源台标改写为同源 /stream 令牌代理：相对/协议相对/http
// 台标经服务端转发，避免 https 页面下浏览器补 https/混合内容拦截；公网 https 台标保持直连，
// 不经 NAS 转发，避免起播时几十张台标图与分片抢出口带宽导致卡顿。
var reTvgLogo = regexp.MustCompile(`tvg-logo="([^"]*)"`)

func rewritePlaylistLogos(body []byte, playlistURL string) []byte {
	base, err := url.Parse(playlistURL)
	if err != nil {
		return body
	}
	return reTvgLogo.ReplaceAllFunc(body, func(m []byte) []byte {
		sub := reTvgLogo.FindSubmatch(m)
		logo := strings.TrimSpace(string(sub[1]))
		if logo == "" || strings.HasPrefix(logo, "data:") || strings.HasPrefix(logo, "https://") {
			return m
		}
		ref, err := url.Parse(logo)
		if err != nil {
			return m
		}
		abs := base.ResolveReference(ref)
		if abs.Scheme != "http" && abs.Scheme != "https" {
			return m
		}
		if playlistURL == "" || isIntranetHost(base.Host) {
			// 自有文件/内网源：台标可跨内网主机，整链可信
			return []byte(`tvg-logo="/stream?s=` + encryptURL(trustedAllTokenPrefix+abs.String()) + `"`)
		}
		if !strings.EqualFold(abs.Host, base.Host) {
			// 公网源异主机台标不继承可信：公网台标正常代理，内网台标按普通源拦截
			return []byte(`tvg-logo="/stream?s=` + encryptURL(abs.String()) + `"`)
		}
		return []byte(`tvg-logo="/stream?s=` + encryptURL(trustedTokenPrefix+abs.String()) + `"`)
	})
}
