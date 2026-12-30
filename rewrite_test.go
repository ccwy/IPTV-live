package main

import (
	"strings"
	"testing"
)

func TestRewriteM3U8StartOffsetAllMedia(t *testing.T) {
	media := "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nseg1.ts\n"
	gitv := rewriteM3U8(media, "https://shangyan-livod-cdn.cmsrict.com/gitv_live/G_CCTV1/index.m3u8", false)
	if !strings.Contains(gitv, "#EXT-X-START:TIME-OFFSET=-24,PRECISE=NO") {
		t.Fatalf("媒体列表应加偏移: %s", gitv)
	}
	migu := rewriteM3U8(media, "https://hlsztemgsplive.miguvideo.com/wd_r2/cctv/cctv1hd/1200/index.m3u8", false)
	if !strings.Contains(migu, "#EXT-X-START:TIME-OFFSET=-24") {
		t.Fatalf("咪咕列表应加偏移: %s", migu)
	}
	// 主列表（只有 EXT-X-STREAM-INF、无 EXTINF）不加
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=4500000,RESOLUTION=1920x1080\nvariant.m3u8\n"
	out := rewriteM3U8(master, "https://example.com/master.m3u8", false)
	if strings.Contains(out, "EXT-X-START") {
		t.Fatalf("主列表不应加偏移: %s", out)
	}
	// 已有 EXT-X-START 不重复加
	withStart := "#EXTM3U\n#EXT-X-START:TIME-OFFSET=-10\n#EXTINF:6,\nseg1.ts\n"
	out = rewriteM3U8(withStart, "https://example.com/index.m3u8", false)
	if strings.Count(out, "#EXT-X-START") != 1 {
		t.Fatalf("已有偏移不应重复加: %s", out)
	}
}
