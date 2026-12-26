package plugins

import (
	"MacArthurGo/internal/adapter/milky"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBiliLiveData(t *testing.T) {
	tests := []struct {
		name       string
		roomReply  string
		masterCode int
		wantRoom   string
		wantURL    string
		wantStatus string
		wantName   string
		wantImage  bool
	}{
		{
			name:       "live short room",
			roomReply:  `{"code":0,"data":{"uid":1472906636,"room_id":22727121,"short_id":6655,"title":"直播标题","keyframe":"https://example.com/cover.jpg","area_name":"游戏","parent_area_name":"娱乐","live_status":1,"online":12601}}`,
			wantRoom:   "短号: 6655",
			wantURL:    "https://live.bilibili.com/6655",
			wantStatus: "直播中\t1.3万人气",
			wantName:   "ywwuyi",
			wantImage:  true,
		},
		{
			name:       "offline room with unavailable master",
			roomReply:  `{"code":0,"data":{"uid":1472906636,"room_id":22727121,"title":"直播标题","area_name":"游戏","parent_area_name":"游戏","live_status":0}}`,
			masterCode: http.StatusServiceUnavailable,
			wantRoom:   "房间号: 22727121",
			wantURL:    "https://live.bilibili.com/22727121",
			wantStatus: "未开播",
		},
		{
			name:      "room API rejects request",
			roomReply: `{"code":-352,"message":"-352"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("User-Agent") != "MacArthurGo/2.0" {
					t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
				}
				switch r.URL.Path {
				case "/room/v1/Room/get_info":
					if got := r.URL.Query().Get("room_id"); got != "6655" {
						t.Errorf("room_id = %q", got)
					}
					fmt.Fprint(w, tt.roomReply)
				case "/live_user/v1/Master/info":
					if got := r.URL.Query().Get("uid"); got != "1472906636" {
						t.Errorf("uid = %q", got)
					}
					if tt.masterCode != 0 {
						w.WriteHeader(tt.masterCode)
						return
					}
					fmt.Fprint(w, `{"code":0,"data":{"info":{"uname":"ywwuyi"}}}`)
				default:
					t.Errorf("unexpected path %q", r.URL.Path)
				}
			}))
			defer server.Close()

			got := (&Bili{}).getLiveDataFromAPI(t.Context(), "6655", server.URL)
			if tt.wantRoom == "" {
				if got != nil {
					t.Fatalf("getLiveDataFromAPI() = %#v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("getLiveDataFromAPI() = nil")
			}
			if got.RoomId != tt.wantRoom || got.Url != tt.wantURL || got.Status != tt.wantStatus || got.User != tt.wantName {
				t.Errorf("live data = %#v", got)
			}
			messages := got.Segments()
			imageCount := 0
			for _, message := range messages {
				if message.Type == "image" {
					imageCount++
				}
			}
			if (imageCount == 1) != tt.wantImage {
				t.Errorf("image count = %d, want image = %t", imageCount, tt.wantImage)
			}
		})
	}
}

func TestBiliSummaryLoginDiagnosis(t *testing.T) {
	previous := essentials.HTTPClient
	t.Cleanup(func() {
		essentials.HTTPClient = previous
		wbiKeys = WbiKeys{}
	})
	for _, tc := range []struct {
		name      string
		code      int
		noCookie  bool
		nav, want string
	}{
		{"logged in", -504, false, `{"code":0,"data":{"isLogin":true}}`, "登录状态正常"},
		{"invalid session", -504, false, `{"code":-101,"data":{"isLogin":false}}`, "私聊 /bili_login"},
		{"nav unavailable", -504, false, `{"code":-504}`, "无法确认登录状态"},
		{"missing cookie", -504, true, "", "缺少 SESSDATA"},
		{"unauthenticated", -101, false, "", "私聊 /bili_login"},
		{"other error", -403, false, "", "code -403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const endpoint = "https://api.bilibili.com/x/web-interface/view/conclusion/get"
			a := &AISummarize{}
			if !tc.noCookie {
				a.LoginInfo = &BiliLogin{Cookies: []*http.Cookie{{Name: "SESSDATA", Value: "test-session"}, {Name: "other", Value: "test-other"}}}
			}
			checks := 0
			essentials.HTTPClient = &http.Client{Transport: chatTestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/x/web-interface/view/conclusion/get" {
					return grokTestResponse(200, fmt.Sprintf(`{"code":%d}`, tc.code)), nil
				}
				if r.URL.String() != "https://api.bilibili.com/x/web-interface/nav" {
					t.Fatalf("unexpected endpoint %s", r.URL.Path)
				}
				if r.Header.Get("Cookie") == "" {
					return grokTestResponse(200, `{"code":-101,"data":{"wbi_img":{"img_url":"https://example.org/0123456789abcdef0123456789abcdef.png","sub_url":"https://example.org/0123456789abcdef0123456789abcdef.png"}}}`), nil
				}
				checks++
				if r.Header.Get("Cookie") != "SESSDATA=test-session" {
					t.Fatal("login check should only send the session cookie")
				}
				return grokTestResponse(200, tc.nav), nil
			})}
			for i := range 2 {
				_, err := a.requestSummary(t.Context(), endpoint, true)
				if err == nil || strings.Contains(err.Error(), "test-session") || (i == 0 && !strings.Contains(err.Error(), tc.want)) {
					t.Fatalf("unexpected diagnosis: %v", err)
				}
				if tc.code == -504 && !strings.Contains(err.Error(), "总结服务调用超时") {
					t.Fatal(err)
				}
			}
			wantChecks := 0
			if tc.nav != "" {
				wantChecks = 1
			}
			if checks != wantChecks {
				t.Fatalf("login checks = %d, want %d", checks, wantChecks)
			}
		})
	}
}

func TestSaveBiliLoginInfoRestrictsExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bili_info.dat")
	if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := saveBiliLoginInfo(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != 0600 {
		t.Errorf("file permissions = %#o, want 0600", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Errorf("file contents = %q", data)
	}
}

func TestBiliMilkyShortLink(t *testing.T) {
	const card = `{"app":"com.tencent.miniapp_01","view":"view_8","meta":{"detail_1":{"title":"哔哩哔哩","qqdocurl":"https:\/\/b23.tv\/IKG9LUu?share_source=qq"}}}`
	const share = "\u00a0" + `【lulu玩白银之城给男主取名JKL 难绷开局10分钟就给他扫墓了【雫るる】-哔哩哔哩】 https\://b23.tv/IKG9LUu`
	for _, tc := range []struct {
		kind, field, value string
	}{
		{"light_app", "json_payload", card},
		{"text", "text", share},
		{"markdown", "content", share},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			payload, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			event := fmt.Sprintf(`{"event_type":"message_receive","self_id":900,"data":{"message_scene":"group","peer_id":100,"sender_id":200,"message_seq":42,"segments":[{"type":%q,"data":{%q:%s}}]}}`, tc.kind, tc.field, payload)
			msg, err := milky.DecodeEvent([]byte(event))
			if err != nil || msg == nil || len(msg.Segments) != 1 {
				t.Fatalf("decoded message = %+v, err = %v", msg, err)
			}
			if tc.kind != "text" && msg.PlainText != "" {
				t.Fatal("non-text segment leaked into plain text")
			}
			checkBiliShortReply(t, msg)
		})
	}
}

func checkBiliShortReply(t *testing.T, msg *bot.Message) {
	t.Helper()
	const videoURL = "https://www.bilibili.com/video/BV1UnCRzbEZD"
	const destination = "https://www.bilibili.com/zh-Hans/video/BV1UnCRzbEZD/?p=1"
	previous := essentials.HTTPClient
	t.Cleanup(func() { essentials.HTTPClient = previous })
	var requests []string
	essentials.HTTPClient = &http.Client{Transport: chatTestTransport(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.String())
		resp := &http.Response{StatusCode: http.StatusOK, Request: req, Header: make(http.Header), Body: http.NoBody}
		switch req.URL.String() {
		case "https://b23.tv/IKG9LUu":
			resp.StatusCode = http.StatusFound
			resp.Header.Set("Location", destination)
		case destination:
		case "https://api.bilibili.com/x/web-interface/view?bvid=BV1UnCRzbEZD":
			resp.Body = io.NopCloser(strings.NewReader(`{"code":0,"data":{"aid":123,"bvid":"BV1UnCRzbEZD","title":"测试视频","owner":{"name":"测试UP"},"ctime":1704067200,"pubdate":1704070800,"stat":{"view":123,"danmaku":4}}}`))
		default:
			t.Fatalf("unexpected request %s", req.URL)
		}
		return resp, nil
	})}
	api := &chatAPI{}
	b := &Bili{AiSummarize: &AISummarize{}}
	b.ReceiveMessage(msg, api.session(t))
	if len(requests) != 3 || len(api.sent) != 1 || api.targets[0] != msg.Target() {
		t.Fatalf("requests = %v, replies = %v", requests, api.sent)
	}
	parts := api.last(t)
	var text strings.Builder
	for _, part := range parts {
		text.WriteString(part.Text)
	}
	if parts[0].Type != bot.ReplyKind || parts[0].Seq != 42 || !strings.Contains(text.String(), "测试视频") || !strings.Contains(text.String(), videoURL) {
		t.Fatal(parts)
	}
	const want = "UP: 测试UP\n投稿时间: 2024-01-01 08:00:00\n播放: 123\t弹幕: 4\n"
	if !strings.Contains(text.String(), want) {
		t.Fatalf("unexpected submission time or line order: %q", text.String())
	}
}

func TestBiliMissingSubmissionTime(t *testing.T) {
	for _, part := range (&VideoData{}).Segments() {
		if strings.Contains(part.Text, "投稿时间") {
			t.Fatalf("unexpected submission time: %q", part.Text)
		}
	}
}

func TestBiliMessageLink(t *testing.T) {
	const text = "文字里的链接 https://www.bilibili.com/video/BV1text"
	for _, tt := range []struct{ name, card, want string }{
		{"localized", `{"meta":{"detail_1":{"qqdocurl":"https://www.bilibili.com/zh-Hans/video/BV1UnCRzbEZD/?p=1"}}}`, "www.bilibili.com/zh-Hans/video/BV1UnCRzbEZD"},
		{"unrelated path", `{"meta":{"detail_1":{"qqdocurl":"https://www.bilibili.com/invalid/video/BV1UnCRzbEZD/"}}}`, text},
		{"mobile", `{"meta":{"detail_1":{"qqdocurl":"https://m.bilibili.com/video/av123?p=2"}}}`, "m.bilibili.com/video/av123"},
		{"video", `{"meta":{"detail_1":{"url":"https://www.bilibili.com/video/BV1abc/?ref=b23.tv/other"}}}`, "www.bilibili.com/video/BV1abc"},
		{"news", `{"meta":{"news":{"jumpUrl":"https://live.bilibili.com/1234?source=qq"}}}`, "live.bilibili.com/1234"},
		{"short", `{"meta":{"detail_1":{"qqdocurl":"bili2233.cn/AbCd"}}}`, "bili2233.cn/AbCd"},
		{"description", `{"meta":{"detail_1":{"desc":"https://b23.tv/a","preview":"https://b23.tv/b"}}}`, text},
		{"unrelated host", `{"meta":{"detail_1":{"qqdocurl":"https://example.org/?url=https://b23.tv/a"}}}`, text},
		{"bad video ID", `{"meta":{"detail_1":{"qqdocurl":"https://www.bilibili.com/video/x"}}}`, text},
		{"broken JSON", `{"meta":{"detail_1":`, text},
	} {
		t.Run(tt.name, func(t *testing.T) {
			msg := &bot.Message{Segments: []bot.Segment{bot.Text(text), {Type: bot.AppKind, JSON: tt.card}}}
			msg.Parse()
			if got := biliMessageLink(msg); got != tt.want || msg.PlainText != text {
				t.Fatalf("link = %q, plain text = %q", got, msg.PlainText)
			}
		})
	}
}
