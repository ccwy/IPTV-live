package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScanPlaylistDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PLAYLIST_DIR", dir)
	for _, n := range []string{"广东联通.m3u", "b.M3U8", "ignore.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#EXTM3U\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Mkdir(filepath.Join(dir, "sub.m3u"), 0o755)
	items := scanPlaylistDir()
	if len(items) != 2 || items[0].Name != "b" || items[1].Name != "广东联通" {
		t.Fatalf("scan = %+v", items)
	}
	all := allBuiltinPlaylists()
	if len(all) != len(builtinPlaylists)+2 {
		t.Fatalf("all = %d", len(all))
	}
}
