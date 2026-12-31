package main

import (
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// DASH: mpd 清单注入 BaseURL 指向 /dash/<令牌>/，分片相对地址经后端代理
func handleMPDResponse(rec *responseRecorder, resp *http.Response, baseUrl string) {
	defer resp.Body.Close()
	buf, err := io.ReadAll(io.LimitReader(resp.Body, maxM3U8Bytes+1))
	if err != nil || len(buf) > maxM3U8Bytes {
		sendJSON(rec, http.StatusBadGateway, map[string]string{"error": "MPD 读取失败"})
		return
	}
	u, _ := url.Parse(baseUrl)
	dir := *u
	dir.Path = path.Dir(u.Path) + "/"
	dir.RawQuery = ""
	token := encryptURL(dir.String())
	content := string(buf)
	// 绝对地址模板/分片：同目录前缀替换为 /dash/令牌/
	content = strings.ReplaceAll(content, dir.String(), "/dash/"+token+"/")
	// 注入 BaseURL（相对分片走代理）
	if !strings.Contains(content, "<BaseURL>") {
		re := regexp.MustCompile(`(<MPD[^>]*>)`)
		content = re.ReplaceAllString(content, "$1<BaseURL>/dash/"+token+"/</BaseURL>")
	}
	setCorsHeaders(rec)
	rec.Header().Set("Content-Type", "application/dash+xml")
	rec.WriteHeader(http.StatusOK)
	_, _ = rec.Write([]byte(content))
}

func handleDash(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/dash/")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	dir, err := decryptURL(parts[0])
	if err != nil {
		sendJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的流参数"})
		return
	}
	target := dir + parts[1]
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	r = r.WithContext(withTrustedSource(r.Context(), urlHost(dir)))
	rec := &responseRecorder{ResponseWriter: w}
	proxyByTargetUrl(rec, r, target)
}
