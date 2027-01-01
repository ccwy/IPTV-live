package main

import (
	"context"
	"strings"
	"sync"
	"time"
)

// HEVC 媒体清单补 CODECS：源清单无 EXT-X-STREAM-INF/CODECS 时 hls.js 按 avc 建轨，
// HEVC 分片喂不进去静默缓冲。后端探测首分片编码，是 HEVC 就包一层主清单补 CODECS。
// 探测结果按清单 URL 缓存 10 分钟，避免每次刷新清单都拉分片。

type hevcProbeEntry struct {
	isHEVC bool
	at     time.Time
}

var (
	hevcProbeCache   = map[string]hevcProbeEntry{}
	hevcProbeCacheMu sync.Mutex
)

func wrapHEVCMediaPlaylist(ctx context.Context, body, baseUrl, trusted string) string {
	// 只处理媒体清单：已有变体声明或无分片的不动
	if strings.Contains(body, "#EXT-X-STREAM-INF") || !strings.Contains(body, "#EXTINF") {
		return body
	}
	if strings.HasSuffix(baseUrl, "#hevcwrap") {
		return body // 已是包装清单指向的媒体清单，不再包
	}
	if !probePlaylistHEVC(ctx, body, baseUrl) {
		return body
	}
	self := "/stream?s=" + encryptStreamURL(baseUrl+"#hevcwrap", baseUrl, trusted)
	return "#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-STREAM-INF:BANDWIDTH=8000000,CODECS=\"hvc1.1.6.L93.B0,mp4a.40.2\"\n" + self + "\n"
}

func probePlaylistHEVC(ctx context.Context, body, baseUrl string) bool {
	hevcProbeCacheMu.Lock()
	if e, ok := hevcProbeCache[baseUrl]; ok && time.Since(e.at) < 10*time.Minute {
		hevcProbeCacheMu.Unlock()
		return e.isHEVC
	}
	hevcProbeCacheMu.Unlock()

	// 取改写后清单第一个分片令牌，解密回源地址探测
	token := ""
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/stream?s=") {
			token = strings.TrimPrefix(line, "/stream?s=")
			if i := strings.Index(token, "&"); i >= 0 {
				token = token[:i]
			}
			break
		}
	}
	isHEVC := false
	if token != "" {
		if segURL, err := decryptURL(token); err == nil {
			segURL = strings.TrimPrefix(segURL, trustedAllTokenPrefix)
			segURL = strings.TrimPrefix(segURL, trustedTokenPrefix)
			if data, err := fetchSegmentHead(ctx, segURL); err == nil && len(data) > 0 {
				isHEVC = probeTS(data).VideoCodec == "H.265"
			}
		}
	}
	hevcProbeCacheMu.Lock()
	hevcProbeCache[baseUrl] = hevcProbeEntry{isHEVC: isHEVC, at: time.Now()}
	hevcProbeCacheMu.Unlock()
	if isHEVC {
		logInfof("[HEVC] 媒体清单补 CODECS url=%s", baseUrl)
	}
	return isHEVC
}
