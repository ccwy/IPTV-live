package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type bitWriter struct {
	data []byte
	cur  byte
	n    int
}

func (w *bitWriter) bit(v int) {
	w.cur = w.cur<<1 | byte(v&1)
	w.n++
	if w.n == 8 {
		w.data = append(w.data, w.cur)
		w.cur, w.n = 0, 0
	}
}
func (w *bitWriter) bits(v, n int) {
	for i := n - 1; i >= 0; i-- {
		w.bit(v >> i)
	}
}
func (w *bitWriter) ue(v int) {
	code := v + 1
	zeros := 0
	for (1 << zeros) <= code {
		zeros++
	}
	zeros--
	for i := 0; i < zeros; i++ {
		w.bit(0)
	}
	w.bits(code, zeros+1)
}
func (w *bitWriter) bytes() []byte {
	w.bit(1)
	for w.n != 0 {
		w.bit(0)
	}
	return w.data
}

func makeSPS() []byte {
	w := &bitWriter{}
	w.bits(100, 8) // High profile
	w.bits(0, 8)
	w.bits(40, 8) // level 4.0
	w.ue(0)
	w.ue(1) // chroma 4:2:0
	w.ue(0)
	w.ue(0)
	w.bit(0)
	w.bit(0) // no scaling matrix
	w.ue(0)
	w.ue(0) // poc type 0
	w.ue(0)
	w.ue(1)
	w.bit(0)
	w.ue(119) // 1920
	w.ue(67)  // 1088 before crop
	w.bit(1)  // frame_mbs_only
	w.bit(1)
	w.bit(1) // cropping
	w.ue(0)
	w.ue(0)
	w.ue(0)
	w.ue(4)  // crop bottom -> 1080
	w.bit(1) // VUI
	w.bit(0)
	w.bit(0)
	w.bit(0)
	w.bit(0)
	w.bit(1) // timing
	w.bits(1, 32)
	w.bits(50, 32)
	w.bit(1)
	rbsp := w.bytes()
	nal := []byte{0x67}
	for i := 0; i < len(rbsp); i++ {
		nal = append(nal, rbsp[i])
		if i >= 2 && rbsp[i] == 3 && rbsp[i-1] == 0 && rbsp[i-2] == 0 {
			// test data has no 00 00 03 sequence needing escape beyond this
		}
	}
	return nal
}

func tsPacket(pid int, pusi bool, payload []byte) []byte {
	pkt := make([]byte, 188)
	for i := range pkt {
		pkt[i] = 0xFF
	}
	pkt[0] = 0x47
	pkt[1] = byte(pid >> 8)
	if pusi {
		pkt[1] |= 0x40
	}
	pkt[2] = byte(pid)
	pkt[3] = 0x10
	copy(pkt[4:], payload)
	return pkt
}

func makeTS() []byte {
	pat := []byte{0, 0x00, 0xB0, 0x0D, 0, 1, 0xC1, 0, 0, 0, 1, 0xE1, 0x00, 0, 0, 0, 0}
	// PMT pid 0x100: video 0x1B pid 0x101, audio AAC 0x0F pid 0x102
	pmtBody := []byte{0x02, 0xB0, 0x17, 0, 1, 0xC1, 0, 0, 0xE1, 0x01, 0xF0, 0,
		0x1B, 0xE1, 0x01, 0xF0, 0,
		0x0F, 0xE1, 0x02, 0xF0, 0,
		0, 0, 0, 0}
	pmt := append([]byte{0}, pmtBody...)
	videoPES := append([]byte{0, 0, 1, 0xE0, 0, 0, 0x80, 0x80, 0}, 0, 0, 0, 1)
	videoPES = append(videoPES, makeSPS()...)
	videoPES = append(videoPES, 0, 0, 0, 1, 0x68, 0xEE, 0x3C, 0x80)
	audioPES := []byte{0, 0, 1, 0xC0, 0, 0, 0x80, 0x80, 0,
		0xFF, 0xF1, 0x4C, 0x80, 0x00, 0x1F, 0xFC, 1, 2, 3, 4}
	var ts []byte
	ts = append(ts, tsPacket(0, true, pat)...)
	ts = append(ts, tsPacket(0x100, true, pmt)...)
	ts = append(ts, tsPacket(0x101, true, videoPES)...)
	ts = append(ts, tsPacket(0x102, true, audioPES)...)
	return ts
}

func TestProbeTS(t *testing.T) {
	s := probeTS(makeTS())
	if s.VideoCodec != "H.264" || s.VideoProfile != "High" {
		t.Fatalf("video=%+v", s)
	}
	if s.Width != 1920 || s.Height != 1080 {
		t.Fatalf("size=%dx%d", s.Width, s.Height)
	}
	if s.FPS != 25 {
		t.Fatalf("fps=%v", s.FPS)
	}
	if s.AudioCodec != "AAC" || s.AudioProfile != "LC" || s.SampleRate != 48000 || s.Channels != 2 {
		t.Fatalf("audio=%+v", s)
	}
}

func TestProbeMP2(t *testing.T) {
	var s streamSpecs
	parseMP2([]byte{0xFF, 0xFD, 0xA4, 0x00, 1, 2, 3}, &s)
	if s.SampleRate != 48000 || s.Channels != 2 || s.AudioBitrate != 192 {
		t.Fatalf("mp2=%+v", s)
	}
}

func TestHandleSpecsToken(t *testing.T) {
	initAesKey()
	// 注入假分片拉取（沙箱网络拦截直连，SSRF 由 dialControl 在生产路径保障）
	origFetch := specsFetch
	specsFetch = func(ctx context.Context, url string) ([]byte, error) { return makeTS(), nil }
	defer func() { specsFetch = origFetch }()
	upstreamURL := "http://example.com/seg.ts"
	// 明文 URL 不接受
	req := httptest.NewRequest("GET", "/specs?url="+upstreamURL, nil)
	rec := httptest.NewRecorder()
	handleSpecs(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("plaintext code=%d", rec.Code)
	}
	// 无效令牌
	req = httptest.NewRequest("GET", "/specs?s=invalid", nil)
	rec = httptest.NewRecorder()
	handleSpecs(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid code=%d", rec.Code)
	}
	// 可信令牌（本地回环需 trusted 前缀绕 SSRF，与内置源分片一致）
	token := encryptURL(trustedTokenPrefix + upstreamURL)
	req = httptest.NewRequest("GET", "/specs?s="+token, nil)
	rec = httptest.NewRecorder()
	handleSpecs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid code=%d body=%s", rec.Code, rec.Body.String())
	}
	var s streamSpecs
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.VideoCodec != "H.264" || s.Width != 1920 || s.AudioCodec != "AAC" {
		t.Fatalf("specs=%+v", s)
	}
}
