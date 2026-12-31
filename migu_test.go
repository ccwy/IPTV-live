package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMiguSign(t *testing.T) {
	// 固定样本：按社区 develop202 实现独立计算的期望值
	got := miguSign(1700000000000, "608807420")
	want := "e8a1036490b1b6d467b938a76e6b1473"
	if got != want {
		t.Fatalf("sign=%s want %s", got, want)
	}
}

func TestMiguDdCalcu(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	got := miguDdCalcu("0123456789abcdef0123456789abcdef", "608807420", now, 3)
	want := "f0e1vd2ac3yb4aa5968778695a4b3c2d1e0f"
	if got != want {
		t.Fatalf("ddCalcu=%s want %s", got, want)
	}
}

func TestMiguFinalURL(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	raw := "http://example.com/a.m3u8?x=1&puData=0123456789abcdef0123456789abcdef"
	got := miguFinalURL(raw, "608807420", now, 3)
	want := raw + "&ddCalcu=f0e1vd2ac3yb4aa5968778695a4b3c2d1e0f&sv=10004&ct=android"
	if got != want {
		t.Fatalf("final=%s want %s", got, want)
	}
	if miguFinalURL("http://example.com/a.m3u8", "1", now, 3) != "http://example.com/a.m3u8" {
		t.Fatal("无 puData 应原样返回")
	}
}

// 咪咕 API 客户端须带 dialControl：直连回环/内网被 SSRF 校验拦截
func TestMiguHTTPClientBlocksPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	if _, err := miguHTTPClient.Get(srv.URL); err == nil {
		t.Fatal("miguHTTPClient 访问 127.0.0.1 应被拦截")
	}
	// 重定向逐跳校验：非 http/https 协议拒绝，超过 5 次拒绝
	req, _ := http.NewRequest(http.MethodGet, "file:///etc/passwd", nil)
	if err := miguHTTPClient.CheckRedirect(req, nil); err == nil {
		t.Fatal("file:// 重定向应被拒绝")
	}
	req2, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
	via := make([]*http.Request, 5)
	if err := miguHTTPClient.CheckRedirect(req2, via); err == nil {
		t.Fatal("超过 5 次重定向应被拒绝")
	}
	if err := miguHTTPClient.CheckRedirect(req2, nil); err != nil {
		t.Fatalf("正常 https 重定向不应拒绝: %v", err)
	}
}

// /migu 仅 PLAYLISTS 配置 migu:// 时启用，未配置 404
func TestMiguRouteGate(t *testing.T) {
	old := builtinPlaylists
	defer func() { builtinPlaylists = old }()

	builtinPlaylists = []playlistItem{{Name: "其他", URL: "https://example.com/a.m3u"}}
	rec := httptest.NewRecorder()
	routeHandler(rec, httptest.NewRequest(http.MethodGet, "/migu?ch=608807420", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未配置咪咕源 /migu 应 404，实际 %d", rec.Code)
	}
	if miguEnabled() {
		t.Fatal("未配置 migu:// 时 miguEnabled 应为 false")
	}

	builtinPlaylists = []playlistItem{{Name: "咪咕", URL: "migu://"}}
	if !miguEnabled() {
		t.Fatal("配置 migu:// 时 miguEnabled 应为 true")
	}
	// 无效频道 id 在取流前返回 400，证明路由已启用且不发网络请求
	rec = httptest.NewRecorder()
	routeHandler(rec, httptest.NewRequest(http.MethodGet, "/migu?ch=abc", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("已配置咪咕源无效 ch 应 400，实际 %d", rec.Code)
	}
}
