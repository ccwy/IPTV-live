package main

// 咪咕内置源：PLAYLISTS 中 url 填 "migu://" 启用。
// 链路参考社区 develop202/migu_video 公开实现：
//   频道表 program-sc.miguvideo.com/live/v2/tv-data/，取流 play.miguvideo.com/playurl/v1/play/playurl
//   sign = MD5(MD5(timestamp+contId+appVersion) + 固定后缀)，salt=1230024，rateType=3 高清(免费)
//   返回地址含 puData，需按 ddCalcu 交织算法补 &ddCalcu=...&sv=10004&ct=android
// 防频控（央视频 bk 教训）：频道表缓存 1 小时、取流结果缓存 8 分钟、同频道串行、失败冷却 60 秒。

import (
	"crypto/md5"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	miguCateURL    = "https://program-sc.miguvideo.com/live/v2/tv-data/1ff892f2b5ab4a79be6e25b69d2f5d05"
	miguDataURL    = "https://program-sc.miguvideo.com/live/v2/tv-data/"
	miguPlayURL    = "https://play.miguvideo.com/playurl/v1/play/playurl"
	miguAppVer     = "26000370"
	miguSalt       = "1230024"
	miguSignSuffix = "3ce941cc3cbc40528bfd1c64f9fdf6c0migu0123"
	miguRateType   = 3 // 高清 720p，免费；4/7/9 需 VIP，本实现不带账号
)

// 镜像为 scratch 无 CA 证书包，TLS 校验须与上游代理同口径（默认跳过），否则 x509 unknown authority
// 咪咕 CDN(openresty) 302 重定向后连接复用会串话(Unsolicited response on idle channel)，流代理禁用 keep-alive
var miguStreamClient = func() *http.Client {
	tr := upstreamClient.Transport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	return &http.Client{CheckRedirect: upstreamClient.CheckRedirect, Transport: tr}
}()

var miguHTTPClient = &http.Client{
	Timeout:   10 * time.Second,
	Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: upstreamInsecureSkipVerify}},
}

func miguMD5(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// miguSign 计算 playurl 接口签名
func miguSign(timestamp int64, contID string) string {
	return miguMD5(miguMD5(strconv.FormatInt(timestamp, 10)+contID+miguAppVer) + miguSignSuffix)
}

// miguDdCalcu 按 android 端交织算法由 puData 生成 ddCalcu（无账号，words[0]="v"）
func miguDdCalcu(puData, programID string, now time.Time) string {
	const keys = "cdabyzwxkl"
	words := []string{"v", "a", "0", "a"}
	dateStr := now.Format("20060102") // 服务端按北京时间校验，调用方传 Asia/Shanghai 时间
	var b strings.Builder
	for i := 0; i < len(puData)/2; i++ {
		b.WriteByte(puData[len(puData)-i-1])
		b.WriteByte(puData[i])
		switch i {
		case 1:
			b.WriteString(words[0])
		case 2:
			b.WriteByte(keys[dateStr[0]-'0'])
		case 3:
			if len(programID) > 6 && programID[6] >= '0' && programID[6] <= '9' {
				b.WriteByte(keys[programID[6]-'0'])
			}
		case 4:
			b.WriteString(words[3])
		}
	}
	return b.String()
}

// miguFinalURL 给接口返回地址补 ddCalcu 后缀；无 puData 时原样返回
func miguFinalURL(rawURL, programID string, now time.Time) string {
	idx := strings.Index(rawURL, "&puData=")
	if idx < 0 {
		return rawURL
	}
	puData := rawURL[idx+len("&puData="):]
	if amp := strings.IndexByte(puData, '&'); amp >= 0 {
		puData = puData[:amp]
	}
	if puData == "" {
		return rawURL
	}
	return rawURL + "&ddCalcu=" + miguDdCalcu(puData, programID, now) + "&sv=10004&ct=android"
}

func miguFetchJSON(url string, headers map[string]string, out any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := miguHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("上游 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// ===== 频道表（缓存 1 小时，失败冷却 60 秒）=====

type miguChannel struct {
	Name  string
	PID   string
	Group string
}

var (
	miguListMu     sync.Mutex
	miguListCache  []miguChannel
	miguListExpiry time.Time
	miguListFailAt time.Time
)

func miguChannels() ([]miguChannel, error) {
	miguListMu.Lock()
	defer miguListMu.Unlock()
	now := time.Now()
	if len(miguListCache) > 0 && now.Before(miguListExpiry) {
		return miguListCache, nil
	}
	if !miguListFailAt.IsZero() && now.Sub(miguListFailAt) < 60*time.Second && len(miguListCache) == 0 {
		return nil, fmt.Errorf("咪咕频道表获取失败，冷却中")
	}
	channels, err := miguFetchChannels()
	if err != nil {
		miguListFailAt = now
		if len(miguListCache) > 0 {
			return miguListCache, nil // 有旧缓存先用旧的，不因上游抖动全挂
		}
		return nil, err
	}
	miguListCache = channels
	miguListExpiry = now.Add(time.Hour)
	miguListFailAt = time.Time{}
	return channels, nil
}

func miguFetchChannels() ([]miguChannel, error) {
	var cateResp struct {
		Body struct {
			LiveList []struct {
				Name   string `json:"name"`
				VomsID string `json:"vomsID"`
			} `json:"liveList"`
		} `json:"body"`
	}
	if err := miguFetchJSON(miguCateURL, nil, &cateResp); err != nil {
		return nil, err
	}
	cates := cateResp.Body.LiveList
	// 央视置首、去掉"热门"重复分类（与社区实现一致）
	sort.SliceStable(cates, func(i, j int) bool { return cates[i].Name == "央视" && cates[j].Name != "央视" })

	seen := map[string]bool{}
	var out []miguChannel
	for _, cate := range cates {
		if cate.Name == "热门" || cate.VomsID == "" {
			continue
		}
		var dataResp struct {
			Body struct {
				DataList []struct {
					Name string `json:"name"`
					PID  string `json:"pID"`
				} `json:"dataList"`
			} `json:"body"`
		}
		if err := miguFetchJSON(miguDataURL+cate.VomsID, nil, &dataResp); err != nil {
			continue // 单分类失败不拖垮全表
		}
		for _, d := range dataResp.Body.DataList {
			if d.Name == "" || d.PID == "" || seen[d.Name] {
				continue
			}
			seen[d.Name] = true
			out = append(out, miguChannel{Name: d.Name, PID: d.PID, Group: cate.Name})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("咪咕频道表为空")
	}
	return out, nil
}

// ===== 取流（缓存 8 分钟、同频道串行、失败冷却 60 秒）=====

type miguPlayEntry struct {
	url     string
	expires time.Time
	failAt  time.Time
}

var (
	miguPlayMu    sync.Mutex
	miguPlayCache = map[string]*miguPlayEntry{}
	miguPlayLocks = map[string]*sync.Mutex{}
)

func miguChannelLock(pid string) *sync.Mutex {
	miguPlayMu.Lock()
	defer miguPlayMu.Unlock()
	l, ok := miguPlayLocks[pid]
	if !ok {
		l = &sync.Mutex{}
		miguPlayLocks[pid] = l
	}
	return l
}

func miguPlayURLFor(pid string) (string, error) {
	lock := miguChannelLock(pid)
	lock.Lock()
	defer lock.Unlock()

	now := time.Now()
	miguPlayMu.Lock()
	entry := miguPlayCache[pid]
	miguPlayMu.Unlock()
	if entry != nil {
		if entry.url != "" && now.Before(entry.expires) {
			return entry.url, nil
		}
		if !entry.failAt.IsZero() && now.Sub(entry.failAt) < 60*time.Second {
			return "", fmt.Errorf("咪咕取流失败，冷却中")
		}
	}

	url, err := miguFetchPlayURL(pid)
	miguPlayMu.Lock()
	if err != nil {
		miguPlayCache[pid] = &miguPlayEntry{failAt: now}
	} else {
		miguPlayCache[pid] = &miguPlayEntry{url: url, expires: now.Add(8 * time.Minute)}
	}
	miguPlayMu.Unlock()
	return url, err
}

func miguFetchPlayURL(pid string) (string, error) {
	ts := time.Now().UnixMilli()
	params := fmt.Sprintf("?sign=%s&rateType=%d&contId=%s&timestamp=%d&salt=%s&flvEnable=false&super4k=false&h265N=false",
		miguSign(ts, pid), miguRateType, pid, ts, miguSalt)
	headers := map[string]string{
		"AppVersion":             "2600037000",
		"TerminalId":             "android",
		"X-UP-CLIENT-CHANNEL-ID": "2600037000-99000-200300220100002",
	}
	var resp struct {
		Rid  string `json:"rid"`
		Body struct {
			URLInfo struct {
				URL string `json:"url"`
			} `json:"urlInfo"`
			Content struct {
				ContID string `json:"contId"`
			} `json:"content"`
		} `json:"body"`
	}
	if err := miguFetchJSON(miguPlayURL+params, headers, &resp); err != nil {
		return "", err
	}
	if resp.Body.URLInfo.URL == "" {
		return "", fmt.Errorf("咪咕取流无地址 rid=%s", resp.Rid)
	}
	contID := resp.Body.Content.ContID
	if contID == "" {
		contID = pid
	}
	cst := time.FixedZone("CST", 8*3600)
	return miguFinalURL(resp.Body.URLInfo.URL, contID, time.Now().In(cst)), nil
}

// ===== HTTP 处理 =====

// handleMiguList 输出咪咕频道 m3u，频道地址为同源 /migu?ch=<pID>
func handleMiguList(rec *responseRecorder, r *http.Request) {
	channels, err := miguChannels()
	if err != nil {
		logWarnf("[MIGU] 频道表失败: %v", err)
		sendJSON(rec, http.StatusBadGateway, map[string]string{"error": "咪咕频道表获取失败: " + err.Error()})
		return
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, ch := range channels {
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-name=\"%s\" group-title=\"%s\",%s\n/migu?ch=%s\n",
			ch.Name, ch.Group, ch.Name, ch.PID)
	}
	setCorsHeaders(rec)
	rec.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	rec.WriteHeader(http.StatusOK)
	_, _ = rec.Write([]byte(b.String()))
}

// handleMigu /migu?ch=<pID> 取流后经现有代理转发（分片重写为 /stream 令牌）；无 ch 输出频道表
func handleMigu(w http.ResponseWriter, r *http.Request) {
	rec := &responseRecorder{ResponseWriter: w}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		rec.Header().Set("Allow", "GET, HEAD")
		sendJSON(rec, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET/HEAD 方法"})
		return
	}
	ch := r.URL.Query().Get("ch")
	if ch == "" {
		handleMiguList(rec, r)
		return
	}
	if !isDigits(ch) {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "无效的频道 id"})
		return
	}
	playURL, err := miguPlayURLFor(ch)
	if err != nil {
		logWarnf("[MIGU] 取流失败 ch=%s: %v", ch, err)
		sendJSON(rec, http.StatusBadGateway, map[string]string{"error": "咪咕取流失败: " + err.Error()})
		return
	}
	if u, err := url.Parse(playURL); err == nil {
		logInfof("[MIGU] 取流成功 ch=%s host=%s path=%s", ch, u.Host, u.Path)
	}
	proxyByTargetUrlClient(rec, r.WithContext(withTrustedSource(r.Context())), playURL, miguStreamClient)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
