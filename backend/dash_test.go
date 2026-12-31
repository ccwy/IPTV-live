package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMPDRewrite(t *testing.T) {
	initAesKey()
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(`<MPD type="static"><Period><SegmentTemplate media="seg-$Number$.m4s"/></Period></MPD>`))}
	rec := &responseRecorder{ResponseWriter: httptest.NewRecorder()}
	handleMPDResponse(rec, resp, "http://example.com/live/manifest.mpd")
	body := rec.ResponseWriter.(*httptest.ResponseRecorder).Body.String()
	if !strings.Contains(body, "<BaseURL>/dash/") {
		t.Fatalf("no BaseURL: %s", body)
	}
}
