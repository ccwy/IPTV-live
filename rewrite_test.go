package main

import (
	"strings"
	"testing"
)

func TestRewriteM3U8StartOffsetOnlyMigu(t *testing.T) {
	media := "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nseg1.ts\n"
	gitv := rewriteM3U8(media, "https://shangyan-livod-cdn.cmsrict.com/gitv_live/G_CCTV1/index.m3u8", false)
	if strings.Contains(gitv, "EXT-X-START") {
		t.Fatalf("非咪咕列表不应加偏移: %s", gitv)
	}
	migu := rewriteM3U8(media, "https://hlsztemgsplive.miguvideo.com/wd_r2/cctv/cctv1hd/1200/index.m3u8", false)
	if !strings.Contains(migu, "#EXT-X-START:TIME-OFFSET=-24") {
		t.Fatalf("咪咕列表应加偏移: %s", migu)
	}
}
