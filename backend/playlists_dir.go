package main

import (
	"bytes"
	"sync"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 持久化订阅源目录：PLAYLIST_DIR（默认 /data/playlists）下的 .m3u/.m3u8 文件
// 自动作为内置源加载，名称取文件名去扩展名；每次请求实时扫描，放新文件不用重启。
func playlistDir() string {
	if v := strings.TrimSpace(os.Getenv("PLAYLIST_DIR")); v != "" {
		return v
	}
	return "/data/playlists"
}

func ensurePlaylistDir() {
	dir := playlistDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logWarnf("订阅源目录创建失败 %s: %v", dir, err)
		return
	}
	logInfof("订阅源目录: %s（.m3u/.m3u8 文件自动加载为内置源）", dir)
	if items := scanPlaylistDir(); len(items) == 0 {
		logInfof("目录订阅源: 无")
	}
}

var (
	playlistDirMu   sync.Mutex
	playlistDirSeen = map[string]string{} // 文件 -> 大小+修改时间签名
)

// scanPlaylistDir 返回目录内订阅源文件（按文件名排序），只认 .m3u/.m3u8 普通文件。
// 增删改变动打日志。
func scanPlaylistDir() []playlistItem {
	dir := playlistDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var items []playlistItem
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".m3u" && ext != ".m3u8" {
			continue
		}
		items = append(items, playlistItem{
			Name: strings.TrimSuffix(name, filepath.Ext(name)),
			File: filepath.Join(dir, name),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].File < items[j].File })
	logPlaylistDirChanges(items)
	return items
}

func logPlaylistDirChanges(items []playlistItem) {
	playlistDirMu.Lock()
	defer playlistDirMu.Unlock()
	current := map[string]string{}
	for _, it := range items {
		sig := ""
		if fi, err := os.Stat(it.File); err == nil {
			sig = fi.ModTime().String() + "/" + int64ToStr(fi.Size())
		}
		current[it.File] = sig
		old, seen := playlistDirSeen[it.File]
		if !seen {
			n := 0
			if data, err := os.ReadFile(it.File); err == nil {
				n = strings.Count(string(data), "#EXTINF")
			}
			logInfof("目录订阅源新增: %s（%d 个频道）", it.Name, n)
		} else if old != sig {
			n := 0
			if data, err := os.ReadFile(it.File); err == nil {
				n = strings.Count(string(data), "#EXTINF")
			}
			logInfof("目录订阅源更新: %s（%d 个频道）", it.Name, n)
		}
	}
	for file := range playlistDirSeen {
		if _, ok := current[file]; !ok {
			logInfof("目录订阅源移除: %s", strings.TrimSuffix(filepath.Base(file), filepath.Ext(file)))
		}
	}
	playlistDirSeen = current
}

func int64ToStr(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// allBuiltinPlaylists 环境变量源在前、目录源在后，实时合并。
func allBuiltinPlaylists() []playlistItem {
	all := make([]playlistItem, 0, len(builtinPlaylists))
	all = append(all, builtinPlaylists...)
	all = append(all, scanPlaylistDir()...)
	return all
}

// servePlaylistFile 读取目录订阅源文件并重写为 /stream 令牌（可信语义同内置源）。
func servePlaylistFile(rec *responseRecorder, file string) {
	// 防路径穿越：文件必须位于订阅源目录内
	dir, err := filepath.EvalSymlinks(playlistDir())
	if err != nil {
		sendJSON(rec, http.StatusInternalServerError, map[string]string{"error": "订阅源目录不可用"})
		return
	}
	// EvalSymlinks 解析软链后再校验，目录内软链指向外部文件也拒绝
	abs, err := filepath.EvalSymlinks(file)
	if err != nil || !strings.HasPrefix(abs, dir+string(os.PathSeparator)) {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "无效的订阅源文件"})
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		sendJSON(rec, http.StatusNotFound, map[string]string{"error": "订阅源文件不存在"})
		return
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxM3U8Bytes+1))
	if err != nil || len(body) > maxM3U8Bytes {
		sendJSON(rec, http.StatusRequestEntityTooLarge, map[string]string{"error": "订阅源文件过大或读取失败"})
		return
	}
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	text := string(body)
	if !looksLikeM3U8(text) {
		sendJSON(rec, http.StatusBadRequest, map[string]string{"error": "订阅源文件不是有效的 m3u/m3u8"})
		return
	}
	rewritten := rewritePlaylistLogos([]byte(rewriteM3U8(text, "", "*")), "")
	setCorsHeaders(rec)
	rec.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	rec.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	rec.Header().Del("Content-Length")
	rec.WriteHeader(http.StatusOK)
	_, _ = rec.Write(rewritten)
}
