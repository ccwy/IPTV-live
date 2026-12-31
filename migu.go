package main

// 咪咕内置源：PLAYLISTS 中 url 填 "migu://" 启用。
// 链路参考社区 develop202/migu_video 公开实现：
//   频道表 program-sc.miguvideo.com/live/v2/tv-data/，取流 play.miguvideo.com/playurl/v1/play/playurl
//   sign = MD5(MD5(timestamp+contId+appVersion) + 固定后缀)，salt=1230024，rateType=3 高清(免费)
//   返回地址含 puData，需按 ddCalcu 交织算法补 &ddCalcu=...&sv=10004&ct=android
// 防频控（央视频 bk 教训）：频道表缓存 1 小时、取流结果缓存 8 分钟、同频道串行、失败冷却 60 秒。

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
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
)

// 账号/画质配置（参考 akiralereal/iptv 的 muserId/mtoken/mrateType/menableH265）：
var (
	miguUserID     = strings.TrimSpace(os.Getenv("MIGU_USER_ID"))
	miguToken      = strings.TrimSpace(os.Getenv("MIGU_TOKEN"))
	miguRateType   = miguEnvRateType()                  // 默认 3=高清720p；2=标清，4=蓝光/7=原画/9=4K 需 VIP
	miguEnableH265 = envBool("MIGU_ENABLE_H265", false) // 默认关，浏览器兼容
)

func miguEnvRateType() int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("MIGU_RATE_TYPE"))); err == nil && v >= 2 {
		return v
	}
	return 3
}

// 镜像为 scratch 无 CA 证书包，TLS 校验须与上游代理同口径（默认跳过），否则 x509 unknown authority
// 咪咕 CDN(openresty) 302 重定向后连接复用会串话(Unsolicited response on idle channel)，流代理禁用 keep-alive
var miguStreamClient = func() *http.Client {
	tr := upstreamClient.Transport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	return &http.Client{CheckRedirect: upstreamClient.CheckRedirect, Transport: tr}
}()

// 咪咕 API 客户端：复用上游 Transport（dialControl SSRF 校验+同口径 TLS），
// 防止咪咕域名 DNS 被劫持/接口重定向到内网时被引到内网；咪咕公网域名不受影响。
// 重定向自动跟随但逐跳校验 scheme 与次数，每跳连接仍经 dialControl 按实际 IP 校验。
var miguHTTPClient = &http.Client{
	Timeout:   10 * time.Second,
	Transport: upstreamClient.Transport.(*http.Transport).Clone(),
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("重定向次数过多")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("不支持的重定向协议: %s", req.URL.Scheme)
		}
		return nil
	},
}

func miguMD5(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// miguSign 计算 playurl 接口签名
func miguSign(timestamp int64, contID string) string {
	return miguMD5(miguMD5(strconv.FormatInt(timestamp, 10)+contID+miguAppVer) + miguSignSuffix)
}

// miguDdCalcu 按 android 端交织算法由 puData 生成 ddCalcu。
// words[0] 随账号变（akiralereal ddCalcuURL.js）：标清固定 "v"；userId 长 4-8 为 "e"；
// 否则取 keys[userId[7]]（userId[7] 为数字时）；无账号 "v"。
func miguDdCalcu(puData, programID string, now time.Time, rateType int) string {
	const keys = "cdabyzwxkl"
	words := []string{"v", "a", "0", "a"}
	if rateType != 2 && miguUserID != "" {
		if len(miguUserID) > 3 && len(miguUserID) <= 8 {
			words[0] = "e"
		} else if len(miguUserID) > 7 && miguUserID[7] >= '0' && miguUserID[7] <= '9' {
			words[0] = string(keys[miguUserID[7]-'0'])
		}
	}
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
func miguFinalURL(rawURL, programID string, now time.Time, rateType int) string {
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
	return rawURL + "&ddCalcu=" + miguDdCalcu(puData, programID, now, rateType) + "&sv=10004&ct=android"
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
	if !miguListFailAt.IsZero() && now.Sub(miguListFailAt) < 15*time.Second && len(miguListCache) == 0 {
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
	// 容器刚启动 DNS 可能未就绪，重试 3 次再失败（频道表低频请求，不刷上游）
	var cateErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
		if cateErr = miguFetchJSON(miguCateURL, nil, &cateResp); cateErr == nil {
			break
		}
	}
	if cateErr != nil {
		return nil, cateErr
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

// miguRateTiers 降档序列：配置档起，失败依次降到 3(720p)、2(标清)，同一次请求内完成不反复刷
func miguRateTiers() []int {
	seen := map[int]bool{}
	var tiers []int
	for _, rt := range []int{miguRateType, 3, 2} {
		if rt >= 2 && !seen[rt] {
			seen[rt] = true
			tiers = append(tiers, rt)
		}
	}
	return tiers
}

func miguFetchPlayURL(pid string) (string, error) {
	var lastErr error
	for _, rt := range miguRateTiers() {
		u, err := miguFetchPlayURLRate(pid, rt)
		if err == nil {
			if rt != miguRateType {
				logInfof("[MIGU] 降档取流成功 ch=%s rateType=%d", pid, rt)
			}
			return u, nil
		}
		lastErr = err
	}
	return "", lastErr
}

func miguFetchPlayURLRate(pid string, rateType int) (string, error) {
	ts := time.Now().UnixMilli()
	h265 := "false"
	if miguEnableH265 {
		h265 = "true"
	}
	params := fmt.Sprintf("?sign=%s&rateType=%d&contId=%s&timestamp=%d&salt=%s&flvEnable=false&super4k=false&h265N=%s",
		miguSign(ts, pid), rateType, pid, ts, miguSalt, h265)
	headers := map[string]string{
		"AppVersion":             "2600037000",
		"TerminalId":             "android",
		"X-UP-CLIENT-CHANNEL-ID": "2600037000-99000-200300220100002",
	}
	// 带账号取流（akiralereal：rateType=2 标清一律游客，其余带 UserId/UserToken 头）
	if rateType != 2 && miguUserID != "" && miguToken != "" {
		headers["UserId"] = miguUserID
		headers["UserToken"] = miguToken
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
		return "", fmt.Errorf("咪咕取流无地址 rid=%s rateType=%d", resp.Rid, rateType)
	}
	contID := resp.Body.Content.ContID
	if contID == "" {
		contID = pid
	}
	cst := time.FixedZone("CST", 8*3600)
	return miguFinalURL(resp.Body.URLInfo.URL, contID, time.Now().In(cst), rateType), nil
}

// 咪咕频道台标：ccwy/iptv-img 仓库 img/<名>.png，经 gh-proxy 加速。
// 映射表为 2026-12-31 按频道名匹配并逐个请求验证存在（70 个）；未匹配频道不输出台标，不硬凑。
var miguLogos = map[string]string{
	"CCTV10科教":   "CCTV10",
	"CCTV11戏曲":   "CCTV11",
	"CCTV12社会与法": "CCTV12",
	"CCTV13新闻":   "CCTV13",
	"CCTV14少儿":   "CCTV14",
	"CCTV15音乐":   "CCTV15",
	"CCTV17农业农村": "CCTV17",
	"CCTV1综合":    "CCTV1",
	"CCTV2财经":    "CCTV2",
	"CCTV3综艺":    "CCTV3",
	"CCTV4中文国际":  "CCTV4",
	"CCTV4欧洲":    "CCTV4欧洲",
	"CCTV4美洲":    "CCTV4美洲",
	"CCTV5+体育赛事": "CCTV5+",
	"CCTV5体育":    "CCTV5",
	"CCTV6电影":    "CCTV6",
	"CCTV7国防军事":  "CCTV7",
	"CCTV8电视剧":   "CCTV8",
	"CCTV9纪录":    "CCTV9",
	"CETV1":      "CETV1",
	"CETV2":      "CETV2",
	"CETV4":      "CETV4",
	"CGTN":       "CGTN",
	"CGTN俄语":     "CGTN俄语",
	"CGTN法语":     "CGTN法语",
	"CHC动作电影":    "CHC动作电影",
	"CHC家庭影院":    "CHC家庭影院",
	"CHC影迷电影":    "CHC影迷电影",
	"三沙卫视":       "三沙卫视",
	"东南卫视":       "东南卫视",
	"东方卫视":       "东方卫视",
	"中华特产":       "中华特产",
	"兵团卫视":       "兵团卫视",
	"北京卫视":       "北京卫视",
	"南京教科频道":     "南京教科频道",
	"南通新闻综合":     "南通新闻综合",
	"发现之旅":       "发现之旅",
	"吉林卫视":       "吉林卫视",
	"嘉佳卡通":       "嘉佳卡通",
	"四海钓鱼":       "四海钓鱼",
	"大湾区卫视":      "大湾区卫视",
	"宁夏卫视":       "宁夏卫视",
	"宿迁新闻综合":     "宿迁新闻综合",
	"山东教育":       "山东教育",
	"广东卫视":       "广东卫视",
	"徐州新闻综合":     "徐州新闻综合",
	"快乐垂钓":       "快乐垂钓",
	"最强综艺趴":      "最强综艺趴",
	"梨园频道":       "梨园频道",
	"武术世界":       "武术世界",
	"江苏卫视":       "江苏卫视",
	"江苏国际":       "江苏国际",
	"江苏教育":       "江苏教育",
	"江西卫视":       "江西卫视",
	"河北卫视":       "河北卫视",
	"河南卫视":       "河南卫视",
	"泰州新闻综合":     "泰州新闻综合",
	"海南卫视":       "海南卫视",
	"淮安新闻综合":     "淮安新闻综合",
	"湖北卫视":       "湖北卫视",
	"环球旅游":       "环球旅游",
	"盐城新闻综合":     "盐城新闻综合",
	"财富天下":       "财富天下",
	"辽宁卫视":       "辽宁卫视",
	"连云港新闻综合":    "连云港新闻综合",
	"重庆卫视":       "重庆卫视",
	"镇江新闻综合":     "镇江新闻综合",
	"陕西卫视":       "陕西卫视",
	"青海卫视":       "青海卫视",
	"黑龙江卫视":      "黑龙江卫视",
}

func miguLogoURL(name string) string {
	file, ok := miguLogos[name]
	if !ok {
		return ""
	}
	return "https://gh-proxy.org/https://raw.githubusercontent.com/ccwy/iptv-img/main/img/" + url.PathEscape(file) + ".png"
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
		logo := ""
		if u := miguLogoURL(ch.Name); u != "" {
			logo = ` tvg-logo="` + u + `"`
		}
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-name=\"%s\"%s group-title=\"%s\",%s\n/migu?ch=%s\n",
			ch.Name, logo, ch.Group, ch.Name, ch.PID)
	}
	setCorsHeaders(rec)
	rec.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	rec.WriteHeader(http.StatusOK)
	_, _ = rec.Write([]byte(b.String()))
}

// miguEnabled PLAYLISTS 是否配置了咪咕源；未配置时 /migu 路由不启用，
// 防止外部直接用本机出口与咪咕账号 token 取流。
func miguEnabled() bool {
	for _, p := range builtinPlaylists {
		if p.URL == "migu://" {
			return true
		}
	}
	return false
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
	proxyByTargetUrlClient(rec, r.WithContext(withTrustedSource(r.Context(), urlHost(playURL))), playURL, miguStreamClient)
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
