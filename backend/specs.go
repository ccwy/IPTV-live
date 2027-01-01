package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 播放规格探测：前端传媒体列表首分片的 /stream?s= 加密令牌，后端解密后 Range 拉取
// 分片头部（≤256KB、短超时）解析 MPEG-TS，只返回探测到的字段，不回源地址。
// 只接受加密令牌，不接受明文 URL，防止变成开放 SSRF 探测口。

const (
	specsMaxBytes = 256 * 1024
	specsTimeout  = 8 * time.Second
)

type streamSpecs struct {
	VideoCodec   string  `json:"videoCodec,omitempty"`
	VideoProfile string  `json:"videoProfile,omitempty"`
	Width        int     `json:"width,omitempty"`
	Height       int     `json:"height,omitempty"`
	FPS          float64 `json:"fps,omitempty"`
	AudioCodec   string  `json:"audioCodec,omitempty"`
	AudioProfile string  `json:"audioProfile,omitempty"`
	SampleRate   int     `json:"sampleRate,omitempty"`
	Channels     int     `json:"channels,omitempty"`
	AudioBitrate int     `json:"audioBitrate,omitempty"` // kbps
}

func handleSpecs(w http.ResponseWriter, r *http.Request) {
	rec := &responseRecorder{ResponseWriter: w}
	if r.Method != http.MethodGet {
		rec.Header().Set("Allow", "GET")
		sendJSON(rec, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET 方法"})
		return
	}
	s := r.URL.Query().Get("s")
	if s == "" {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "缺少 s 参数"})
		return
	}
	targetURL, err := decryptURL(s)
	if err != nil {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "无效的流参数"})
		return
	}
	ctx := r.Context()
	if strings.HasPrefix(targetURL, trustedAllTokenPrefix) {
		targetURL = strings.TrimPrefix(targetURL, trustedAllTokenPrefix)
		ctx = withTrustedSource(ctx, "*")
	} else if strings.HasPrefix(targetURL, trustedTokenPrefix) {
		targetURL = strings.TrimPrefix(targetURL, trustedTokenPrefix)
		ctx = withTrustedSource(ctx, urlHost(targetURL))
	}
	data, err := specsFetch(ctx, targetURL)
	if err != nil || len(data) == 0 {
		// 探测失败返回空对象，前端静默降级，不影响播放
		sendJSON(rec, http.StatusOK, streamSpecs{})
		return
	}
	sendJSON(rec, http.StatusOK, probeTS(data))
}

// specsFetch 可注入以便单测（生产为 fetchSegmentHead）
var specsFetch = fetchSegmentHead

// fetchSegmentHead Range 拉取分片头部；手动跟随重定向（upstreamClient 禁自动重定向，
// 且其 Transport 带 SSRF dialControl，内网目标仍受白名单/可信源约束）。
func fetchSegmentHead(ctx context.Context, targetURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, specsTimeout)
	defer cancel()
	current := targetURL
	for depth := 0; depth <= 3; depth++ {
		target, err := url.Parse(current)
		if err == nil {
			if th := trustedHost(ctx); th != "" && th != "*" && !strings.EqualFold(target.Host, th) {
				ctx = withTrustedSource(ctx, "") // 重定向异主机失去可信
			}
		}
		if err != nil || (target.Scheme != "http" && target.Scheme != "https") {
			return nil, errInvalidSpecsTarget
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", upstreamUserAgent)
		req.Header.Set("Referer", target.Scheme+"://"+target.Host+"/")
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Range", "bytes=0-262143")
		req.Host = target.Host
		resp, err := upstreamClient.Do(req)
		if err != nil {
			return nil, err
		}
		if isRedirectStatus(resp.StatusCode) {
			location := resp.Header.Get("Location")
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
			resp.Body.Close()
			if location == "" {
				return nil, errInvalidSpecsTarget
			}
			next, err := resolveLocation(location, current)
			if err != nil {
				return nil, err
			}
			current = next
			continue
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			resp.Body.Close()
			return nil, errInvalidSpecsTarget
		}
		// 源站忽略 Range 时也只读上限字节、读够立即断开，不整段下载抢播放带宽
		data, err := io.ReadAll(io.LimitReader(resp.Body, specsMaxBytes))
		resp.Body.Close()
		return data, err
	}
	return nil, errInvalidSpecsTarget
}

type specsError string

func (e specsError) Error() string { return string(e) }

const errInvalidSpecsTarget = specsError("invalid specs target")

// ---- MPEG-TS 解析 ----

var tsStreamCodec = map[byte]struct {
	name  string
	video bool
}{
	0x1B: {"H.264", true},
	0x24: {"H.265", true},
	0x42: {"AVS", true},
	0xD2: {"AVS2", true},
	0x10: {"MPEG-4", true},
	0x02: {"MPEG-2", true},
	0x01: {"MPEG-1", true},
	0x0F: {"AAC", false},
	0x11: {"AAC", false}, // LATM
	0x03: {"MP2", false},
	0x04: {"MP2", false},
	0x06: {"AC3", false}, // 私有流，常见 AC3/DTS，需描述符区分，此处不硬报
	0x81: {"AC3", false},
	0x87: {"EAC3", false},
	0x84: {"EAC3", false},
}

func probeTS(data []byte) streamSpecs {
	var specs streamSpecs
	// 找同步字节对齐（188 包长）
	off := -1
	for i := 0; i+188*2 < len(data) && i < 4096; i++ {
		if data[i] == 0x47 && data[i+188] == 0x47 {
			off = i
			break
		}
	}
	if off < 0 {
		return specs
	}
	pmtPID := -1
	streamType := map[int]byte{}
	payloads := map[int][]byte{}
	for p := off; p+188 <= len(data); p += 188 {
		pkt := data[p : p+188]
		if pkt[0] != 0x47 {
			break
		}
		pusi := pkt[1]&0x40 != 0
		pid := int(pkt[1]&0x1F)<<8 | int(pkt[2])
		afc := (pkt[3] >> 4) & 0x03
		if afc == 0 || afc == 2 {
			continue
		}
		hdr := 4
		if afc == 3 {
			hdr += 1 + int(pkt[4])
			if hdr >= 188 {
				continue
			}
		}
		payload := pkt[hdr:]
		switch {
		case pid == 0 && pusi: // PAT
			if pid2, ok := parsePAT(payload); ok {
				pmtPID = pid2
			}
		case pid == pmtPID && pusi: // PMT
			for pid2, st := range parsePMT(payload) {
				streamType[pid2] = st
			}
		default:
			if _, known := streamType[pid]; known && len(payloads[pid]) < 256*1024 {
				payloads[pid] = append(payloads[pid], payload...)
			}
		}
	}
	for pid, st := range streamType {
		info, ok := tsStreamCodec[st]
		if !ok {
			continue
		}
		if info.video && specs.VideoCodec == "" {
			specs.VideoCodec = info.name
			if st == 0x1B {
				parseH264SPS(payloads[pid], &specs)
			}
			if st == 0x24 {
				parseHEVCSPS(payloads[pid], &specs)
			}
		}
		if !info.video && specs.AudioCodec == "" && st != 0x06 {
			specs.AudioCodec = info.name
			switch st {
			case 0x0F:
				parseADTS(payloads[pid], &specs)
			case 0x03, 0x04:
				parseMP2(payloads[pid], &specs)
			}
		}
	}
	return specs
}

func parsePAT(payload []byte) (int, bool) {
	if len(payload) < 1 {
		return 0, false
	}
	p := payload[1+int(payload[0]):] // pointer_field
	if len(p) < 12 || p[0] != 0x00 {
		return 0, false
	}
	sectionLen := int(p[1]&0x0F)<<8 | int(p[2])
	end := 3 + sectionLen - 4 // 去 CRC
	if end > len(p) {
		end = len(p)
	}
	for i := 8; i+4 <= end; i += 4 {
		program := int(p[i])<<8 | int(p[i+1])
		pid := int(p[i+2]&0x1F)<<8 | int(p[i+3])
		if program != 0 {
			return pid, true
		}
	}
	return 0, false
}

func parsePMT(payload []byte) map[int]byte {
	out := map[int]byte{}
	if len(payload) < 1 {
		return out
	}
	p := payload[1+int(payload[0]):]
	if len(p) < 12 || p[0] != 0x02 {
		return out
	}
	sectionLen := int(p[1]&0x0F)<<8 | int(p[2])
	end := 3 + sectionLen - 4
	if end > len(p) {
		end = len(p)
	}
	if len(p) < 12 {
		return out
	}
	progInfoLen := int(p[10]&0x0F)<<8 | int(p[11])
	i := 12 + progInfoLen
	for i+5 <= end {
		st := p[i]
		pid := int(p[i+1]&0x1F)<<8 | int(p[i+2])
		esInfoLen := int(p[i+3]&0x0F)<<8 | int(p[i+4])
		out[pid] = st
		i += 5 + esInfoLen
	}
	return out
}

// ---- H.264 SPS ----

type bitReader struct {
	data []byte
	pos  int
}

func (b *bitReader) bit() int {
	if b.pos/8 >= len(b.data) {
		return 0
	}
	v := (b.data[b.pos/8] >> (7 - uint(b.pos%8))) & 1
	b.pos++
	return int(v)
}
func (b *bitReader) bits(n int) int {
	v := 0
	for i := 0; i < n; i++ {
		v = v<<1 | b.bit()
	}
	return v
}
func (b *bitReader) ue() int {
	zeros := 0
	for zeros < 32 && b.bit() == 0 {
		zeros++
	}
	if zeros == 0 {
		return 0
	}
	return (1<<zeros - 1) + b.bits(zeros)
}
func (b *bitReader) se() int {
	v := b.ue()
	if v%2 == 0 {
		return -v / 2
	}
	return (v + 1) / 2
}

func parseH264SPS(payload []byte, specs *streamSpecs) {
	// 在 PES 载荷中找 SPS NAL（00 00 01 / 00 00 00 01 后 nal_type=7）
	for i := 0; i+4 < len(payload); i++ {
		start := -1
		if payload[i] == 0 && payload[i+1] == 0 && payload[i+2] == 1 {
			start = i + 3
		} else if i+5 < len(payload) && payload[i] == 0 && payload[i+1] == 0 && payload[i+2] == 0 && payload[i+3] == 1 {
			start = i + 4
		}
		if start < 0 || start >= len(payload) || payload[start]&0x1F != 7 {
			continue
		}
		end := len(payload)
		for j := start + 1; j+3 < len(payload); j++ {
			if payload[j] == 0 && payload[j+1] == 0 && (payload[j+2] == 1 || (payload[j+2] == 0 && j+3 < len(payload) && payload[j+3] == 1)) {
				end = j
				break
			}
		}
		if parseSPS(payload[start:end], specs) {
			return
		}
	}
}

func parseSPS(nal []byte, specs *streamSpecs) bool {
	if len(nal) < 4 {
		return false
	}
	// RBSP 去防竞争字节 00 00 03 -> 00 00
	rbsp := make([]byte, 0, len(nal))
	for i := 1; i < len(nal); i++ {
		if i+2 < len(nal) && nal[i] == 0 && nal[i+1] == 0 && nal[i+2] == 3 {
			rbsp = append(rbsp, 0, 0)
			i += 2
			continue
		}
		rbsp = append(rbsp, nal[i])
	}
	br := &bitReader{data: rbsp}
	profileIDC := br.bits(8)
	br.bits(8) // constraint flags
	levelIDC := br.bits(8)
	br.ue() // sps id
	chroma := 1
	if profileIDC == 100 || profileIDC == 110 || profileIDC == 122 || profileIDC == 244 ||
		profileIDC == 44 || profileIDC == 83 || profileIDC == 86 || profileIDC == 118 ||
		profileIDC == 128 || profileIDC == 138 || profileIDC == 139 || profileIDC == 134 || profileIDC == 135 {
		chroma = br.ue()
		if chroma == 3 {
			br.bit()
		}
		br.ue() // bit_depth_luma-8
		br.ue() // bit_depth_chroma-8
		br.bit()
		if br.bit() == 1 { // seq_scaling_matrix_present
			n := 8
			if chroma != 3 {
				n = 12
			}
			for i := 0; i < n; i++ {
				if br.bit() == 1 {
					size := 16
					if i >= 6 {
						size = 64
					}
					last, next := 8, 8
					for j := 0; j < size; j++ {
						if next != 0 {
							delta := br.se()
							next = (last + delta + 256) % 256
						}
						if next != 0 {
							last = next
						}
					}
				}
			}
		}
	}
	br.ue() // log2_max_frame_num-4
	pocType := br.ue()
	if pocType == 0 {
		br.ue()
	} else if pocType == 1 {
		br.bit()
		br.se()
		br.se()
		for i, n := 0, br.ue(); i < n; i++ {
			br.se()
		}
	}
	br.ue() // max_num_ref_frames
	br.bit()
	widthMBs := br.ue() + 1
	heightMap := br.ue() + 1
	frameMBSOnly := br.bit()
	if frameMBSOnly == 0 {
		br.bit() // mb_adaptive
	}
	br.bit() // direct_8x8
	cropL, cropR, cropT, cropB := 0, 0, 0, 0
	if br.bit() == 1 {
		cropL, cropR, cropT, cropB = br.ue(), br.ue(), br.ue(), br.ue()
	}
	// VUI
	fps := 0.0
	if br.bit() == 1 {
		if br.bit() == 1 { // aspect_ratio
			if br.bits(8) == 255 {
				br.bits(16)
				br.bits(16)
			}
		}
		if br.bit() == 1 {
			br.bit()
		}
		if br.bit() == 1 { // video_signal_type
			br.bits(3)
			br.bit()
			if br.bit() == 1 {
				br.bits(8)
				br.bits(8)
				br.bits(8)
			}
		}
		if br.bit() == 1 { // chroma_loc
			br.ue()
			br.ue()
		}
		if br.bit() == 1 { // timing_info
			numUnits := br.bits(16)<<16 | br.bits(16)
			timeScale := br.bits(16)<<16 | br.bits(16)
			br.bit() // fixed_frame_rate
			if numUnits > 0 && timeScale > 0 {
				fps = float64(timeScale) / (2 * float64(numUnits))
			}
		}
	}
	width := widthMBs*16 - (cropL+cropR)*2
	height := (2-frameMBSOnly)*heightMap*16 - (cropT+cropB)*2*(2-frameMBSOnly)
	if width <= 0 || height <= 0 || width > 16384 || height > 16384 {
		return false
	}
	specs.Width, specs.Height = width, height
	if fps > 0 && fps <= 240 {
		specs.FPS = fps
	}
	profiles := map[int]string{66: "Baseline", 77: "Main", 88: "Extended", 100: "High", 110: "High 10", 122: "High 4:2:2", 244: "High 4:4:4", 44: "CAVLC 4:4:4"}
	if name, ok := profiles[profileIDC]; ok {
		specs.VideoProfile = name
	}
	_ = levelIDC
	return true
}

// ---- AAC ADTS / MP2 ----

var aacSampleRates = []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

func parseADTS(payload []byte, specs *streamSpecs) {
	for i := 0; i+7 < len(payload); i++ {
		if payload[i] != 0xFF || payload[i+1]&0xF6 != 0xF0 {
			continue
		}
		profile := int(payload[i+2]>>6) + 1
		srIdx := int(payload[i+2]>>2) & 0x0F
		channels := int(payload[i+2]&0x01)<<2 | int(payload[i+3]>>6)
		if srIdx >= len(aacSampleRates) || channels > 8 {
			continue
		}
		specs.SampleRate = aacSampleRates[srIdx]
		if channels == 7 {
			channels = 8
		}
		specs.Channels = channels
		specs.AudioProfile = map[int]string{1: "Main", 2: "LC", 3: "SSR", 4: "LTP"}[profile]
		return
	}
}

var mp2Bitrates = []int{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384}
var mp2SampleRates = []int{44100, 48000, 32000}

func parseMP2(payload []byte, specs *streamSpecs) {
	for i := 0; i+4 < len(payload); i++ {
		if payload[i] != 0xFF || payload[i+1]&0xE0 != 0xE0 {
			continue
		}
		layer := (payload[i+1] >> 1) & 0x03
		if layer != 2 { // Layer II
			continue
		}
		brIdx := int(payload[i+2] >> 4)
		srIdx := int(payload[i+2]>>2) & 0x03
		mode := int(payload[i+3] >> 6)
		if brIdx == 0 || brIdx >= len(mp2Bitrates) || srIdx >= len(mp2SampleRates) {
			continue
		}
		specs.AudioBitrate = mp2Bitrates[brIdx]
		specs.SampleRate = mp2SampleRates[srIdx]
		if mode == 3 {
			specs.Channels = 1
		} else {
			specs.Channels = 2
		}
		return
	}
}

// ---- HEVC SPS：解析 profile_tier_level 生成 hvc1 CODECS 字符串 ----
// CODECS 格式 hvc1.<profile_space><profile_idc>.<compat_flags hex>.L<level>.<constraints hex>
// 例 hvc1.1.6.L93.B0 = Main profile, level 3.1
func parseHEVCSPS(payload []byte, specs *streamSpecs) {
	for i := 0; i+4 < len(payload); i++ {
		start := -1
		if payload[i] == 0 && payload[i+1] == 0 && payload[i+2] == 1 {
			start = i + 3
		} else if i+5 < len(payload) && payload[i] == 0 && payload[i+1] == 0 && payload[i+2] == 0 && payload[i+3] == 1 {
			start = i + 4
		}
		if start < 0 || start+2 >= len(payload) {
			continue
		}
		nalType := (payload[start] >> 1) & 0x3F
		if nalType != 33 { // SPS
			continue
		}
		end := len(payload)
		for j := start + 2; j+3 < len(payload); j++ {
			if payload[j] == 0 && payload[j+1] == 0 && (payload[j+2] == 1 || (payload[j+2] == 0 && j+3 < len(payload) && payload[j+3] == 1)) {
				end = j
				break
			}
		}
		if parseHEVCSPSNAL(payload[start:end], specs) {
			return
		}
	}
}

func parseHEVCSPSNAL(nal []byte, specs *streamSpecs) bool {
	if len(nal) < 4 {
		return false
	}
	// RBSP 去防竞争字节
	rbsp := make([]byte, 0, len(nal))
	for i := 2; i < len(nal); i++ { // 跳 2 字节 NAL 头
		if i+2 < len(nal) && nal[i] == 0 && nal[i+1] == 0 && nal[i+2] == 3 {
			rbsp = append(rbsp, 0, 0)
			i += 2
			continue
		}
		rbsp = append(rbsp, nal[i])
	}
	br := &bitReader{data: rbsp}
	br.bits(4) // sps_video_parameter_set_id
	maxSubLayers := br.bits(3)
	br.bit() // sps_temporal_id_nesting
	// profile_tier_level(1, maxSubLayers)
	profileSpace := br.bits(2)
	tier := br.bit()
	profileIDC := br.bits(5)
	compat := uint32(br.bits(32))
	constraints := make([]byte, 6)
	for i := range constraints {
		constraints[i] = byte(br.bits(8))
	}
	levelIDC := br.bits(8)
	_ = maxSubLayers
	_ = tier
	if profileIDC == 0 || levelIDC == 0 {
		return false
	}
	// compat flags 按位反转后 hex（RFC 6381 / ISO 14496-15 规定）
	var rev uint32
	for i := 0; i < 32; i++ {
		if compat&(1<<uint(i)) != 0 {
			rev |= 1 << uint(31-i)
		}
	}
	// constraints 尾部零字节省略
	cEnd := len(constraints)
	for cEnd > 0 && constraints[cEnd-1] == 0 {
		cEnd--
	}
	spaceStr := ""
	if profileSpace > 0 {
		spaceStr = string(rune('A' + profileSpace - 1))
	}
	tierStr := "L"
	if tier == 1 {
		tierStr = "H"
	}
	codecs := "hvc1." + spaceStr + itoa(profileIDC) + "." + hexUpper(rev) + "." + tierStr + itoa(levelIDC)
	if cEnd > 0 {
		codecs += "."
		for i := 0; i < cEnd; i++ {
			codecs += hexByte(constraints[i])
		}
	}
	specs.VideoProfile = codecs
	return true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func hexUpper(v uint32) string {
	const digits = "0123456789ABCDEF"
	if v == 0 {
		return "0"
	}
	s := ""
	for v > 0 {
		s = string(digits[v&0xF]) + s
		v >>= 4
	}
	return s
}

func hexByte(b byte) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[b>>4], digits[b&0xF]})
}
