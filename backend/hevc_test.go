package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestWrapHEVC(t *testing.T) {
	// 主清单不动
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\n/stream?s=x\n"
	if got := wrapHEVCMediaPlaylist(context.Background(), master, "http://a/b.m3u8", ""); got != master {
		t.Fatal("master should be unchanged")
	}
	// 已包装指向的媒体清单不再包
	media := "#EXTM3U\n#EXTINF:6,\n/stream?s=x\n"
	if got := wrapHEVCMediaPlaylist(context.Background(), media, "http://a/b.m3u8#hevcwrap", ""); got != media {
		t.Fatal("wrapped media should be unchanged")
	}
	// 探测缓存命中 HEVC 时包一层
	hevcProbeCacheMu.Lock()
	hevcProbeCache["http://a/hevc.m3u8"] = hevcProbeEntry{isHEVC: true, at: time.Now()}
	hevcProbeCacheMu.Unlock()
	got := wrapHEVCMediaPlaylist(context.Background(), media, "http://a/hevc.m3u8", "")
	if !strings.Contains(got, `CODECS="hvc1.1.6.L93.B0,mp4a.40.2"`) || !strings.Contains(got, "/stream?s=") {
		t.Fatalf("expected wrapped master, got %q", got)
	}
	// 非 HEVC 不包
	hevcProbeCacheMu.Lock()
	hevcProbeCache["http://a/avc.m3u8"] = hevcProbeEntry{isHEVC: false, at: time.Now()}
	hevcProbeCacheMu.Unlock()
	if got := wrapHEVCMediaPlaylist(context.Background(), media, "http://a/avc.m3u8", ""); got != media {
		t.Fatal("avc media should be unchanged")
	}
}
