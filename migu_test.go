package main

import (
	"testing"
	"time"
)

func TestMiguSign(t *testing.T) {
	// 固定样本：按社区 develop202 实现独立计算的期望值
	got := miguSign(1700000000000, "608807420")
	want := "e8a1036490b1b6d467b938a76e6b1473"
	if got != want {
		t.Fatalf("sign=%s want %s", got, want)
	}
}

func TestMiguDdCalcu(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	got := miguDdCalcu("0123456789abcdef0123456789abcdef", "608807420", now, 3)
	want := "f0e1vd2ac3yb4aa5968778695a4b3c2d1e0f"
	if got != want {
		t.Fatalf("ddCalcu=%s want %s", got, want)
	}
}

func TestMiguFinalURL(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	raw := "http://example.com/a.m3u8?x=1&puData=0123456789abcdef0123456789abcdef"
	got := miguFinalURL(raw, "608807420", now, 3)
	want := raw + "&ddCalcu=f0e1vd2ac3yb4aa5968778695a4b3c2d1e0f&sv=10004&ct=android"
	if got != want {
		t.Fatalf("final=%s want %s", got, want)
	}
	if miguFinalURL("http://example.com/a.m3u8", "1", now, 3) != "http://example.com/a.m3u8" {
		t.Fatal("无 puData 应原样返回")
	}
}
