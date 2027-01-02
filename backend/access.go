package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"iptv-live/frontend"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 整站访问密码：环境变量 ACCESS_PASSWORD 设置后，打开页面先输密码，
// 未解锁时所有接口（除 /access 登录与 /health）一律 401。
// 与 LOAD_PASSWORD 独立：ACCESS_PASSWORD 管整站浏览/播放，
// LOAD_PASSWORD 只管添加自定义源/上传。留空或 "-" 不启用。
var accessPassword = envOptional("ACCESS_PASSWORD")

// accessValid 校验整站访问令牌（复用会话令牌池，header X-Access-Token 或 cookie iptv_access）
func accessValid(r *http.Request) bool {
	if accessPassword == "" {
		return true
	}
	if sessionValid(r.Header.Get("X-Access-Token")) {
		return true
	}
	if c, err := r.Cookie("iptv_access"); err == nil && sessionValid(c.Value) {
		return true
	}
	return false
}

// requireAccess 整站门禁：未解锁返回 401，页面请求返回密码页
func requireAccess(w http.ResponseWriter, r *http.Request) bool {
	if accessValid(r) {
		return true
	}
	// 静态资源放行：关浏览器重开标签时页面从缓存恢复、cookie 已失效，
	// CSS/JS 被拦成密码页会导致裸 HTML；资源本身不含敏感信息
	if strings.HasPrefix(r.URL.Path, "/css/") || strings.HasPrefix(r.URL.Path, "/js/") ||
		strings.HasPrefix(r.URL.Path, "/img/") {
		return true
	}
	if r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/stream") &&
		!strings.HasPrefix(r.URL.Path, "/proxy") && !strings.HasPrefix(r.URL.Path, "/dash/") &&
		!strings.HasPrefix(r.URL.Path, "/migu") && !strings.HasPrefix(r.URL.Path, "/playlist") &&
		!strings.HasPrefix(r.URL.Path, "/config") && !strings.HasPrefix(r.URL.Path, "/specs") {
		serveAccessPage(w)
		return false
	}
	sendJSON(w, http.StatusUnauthorized, map[string]string{"error": "需要访问密码"})
	return false
}

// handleAccess POST /access 用访问密码换令牌（cookie 会话级，关浏览器失效）
func handleAccess(w http.ResponseWriter, r *http.Request) {
	rec := &responseRecorder{ResponseWriter: w}
	if r.Method != http.MethodPost {
		rec.Header().Set("Allow", "POST")
		sendJSON(rec, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST 方法"})
		return
	}
	if accessPassword == "" {
		sendJSON(rec, http.StatusOK, map[string]any{"authRequired": false})
		return
	}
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
	if subtle.ConstantTimeCompare([]byte(body.Password), []byte(accessPassword)) != 1 {
		time.Sleep(500 * time.Millisecond)
		logWarnf("[ACCESS] 密码错误 client=%s", r.RemoteAddr)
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
	http.SetCookie(rec, &http.Cookie{
		Name:     "iptv_access",
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	sendJSON(rec, http.StatusOK, map[string]any{"ok": true})
}

func serveAccessPage(w http.ResponseWriter) {
	data, err := frontend.StaticFS.ReadFile("access.html")
	if err != nil {
		sendJSON(w, http.StatusUnauthorized, map[string]string{"error": "需要访问密码"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write(data)
}
