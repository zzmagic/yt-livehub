package douyin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestExtractRoomID(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"https://live.douyin.com/80017709309", "80017709309", false},
		{"https://live.douyin.com/80017709309?enter_from=web", "80017709309", false},
		{"80017709309", "80017709309", false},
		{"https://v.douyin.com/iRNBho6u/", "", true},
		{"", "", true},
	}
	for _, tc := range cases {
		got, err := ExtractRoomID(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("ExtractRoomID(%q) expected err, got %q", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("ExtractRoomID(%q) = (%q, %v), want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestParserRefreshSessionOn444AndSelectQuality(t *testing.T) {
	var sessionHits atomic.Int32
	var apiHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/session":
			n := sessionHits.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "ttwid", Value: "tok-" + string(rune('0'+n))})
			w.WriteHeader(http.StatusOK)
		case "/room":
			n := apiHits.Add(1)
			if n == 1 {
				// 首次返回 444，应触发自动刷新 ttwid 后重试成功。
				w.WriteHeader(444)
				return
			}
			if !strings.Contains(r.Header.Get("Cookie"), "ttwid=tok-2") {
				t.Errorf("expected refreshed ttwid=tok-2 in cookie, got %q", r.Header.Get("Cookie"))
			}
			if !strings.Contains(r.Header.Get("Cookie"), "sessionid=user123") {
				t.Errorf("expected merged user cookie, got %q", r.Header.Get("Cookie"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"data": {
					"data": [{
						"status": 2,
						"title": "深夜音乐电台",
						"owner": {"nickname": "测试主播"},
						"stream_url": {
							"flv_pull_url": {
								"HD1": "https://pull.example.com/hd.flv"
							},
							"live_core_sdk_data": {
								"pull_data": {
									"stream_data": "{\"data\":{\"uhd\":{\"main\":{\"flv\":\"https://pull.example.com/uhd.flv\",\"hls\":\"https://pull.example.com/uhd.m3u8\"}}}}"
								}
							}
						}
					}]
				}
			}`))
		}
	}))
	defer srv.Close()

	p := NewParser()
	p.sessionURL = srv.URL + "/session"
	p.roomAPIURL = srv.URL + "/room"

	info, err := p.Parse(context.Background(), "https://live.douyin.com/123456", "ttwid=old; sessionid=user123", "ORIGIN")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !info.IsLive || info.AnchorName != "测试主播" || info.RoomTitle != "深夜音乐电台" {
		t.Fatalf("unexpected info: %+v", info)
	}
	// ORIGIN 缺失时应平滑降级到 FULL_HD1 (uhd) 的 flv。
	if info.StreamURL != "https://pull.example.com/uhd.flv" || info.StreamType != "flv" {
		t.Fatalf("unexpected stream selection: url=%q type=%q", info.StreamURL, info.StreamType)
	}
	if sessionHits.Load() != 2 || apiHits.Load() != 2 {
		t.Fatalf("expected 2 session hits and 2 api hits, got %d/%d", sessionHits.Load(), apiHits.Load())
	}
}

func TestParseRoomFinishedOffline(t *testing.T) {
	info, err := parseRoomResponse([]byte(`{"data":{"message":"room has finished","data":[]}}`), "99999", "ORIGIN")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if info.IsLive || info.StreamURL != "" {
		t.Fatalf("expected offline room, got %+v", info)
	}
}
