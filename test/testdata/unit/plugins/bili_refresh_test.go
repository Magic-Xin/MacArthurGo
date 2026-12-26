package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func testBiliSession() *BiliLogin {
	return &BiliLogin{Cookies: []*http.Cookie{
		{Name: "SESSDATA", Value: "old-session"},
		{Name: "bili_jct", Value: "old-csrf"},
		{Name: "DedeUserID", Value: "123"},
	}, RefreshToken: "old-token"}
}

func mockBiliRequests(t *testing.T, handler chatTestTransport) {
	t.Helper()
	prev := essentials.HTTPClient
	essentials.HTTPClient = &http.Client{Transport: handler}
	t.Cleanup(func() { essentials.HTTPClient = prev })
}

func TestBiliRefreshTransaction(t *testing.T) {
	for _, mode := range []string{"success", "invalid candidate", "cannot save", "interrupted confirmation", "incomplete response"} {
		t.Run(mode, func(t *testing.T) {
			t.Chdir(t.TempDir())
			a := &AISummarize{}
			old := testBiliSession()
			if err := a.storeLogin(old); err != nil {
				t.Fatal(err)
			}
			rotations, confirms := 0, 0
			mockBiliRequests(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Scheme != "https" || r.URL.RawQuery != "" {
					t.Fatal("insecure request")
				}
				sess, err := r.Cookie("SESSDATA")
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case r.URL.String() == biliPassport+"cookie/info":
					if sess.Value == "new-session" {
						return grokTestResponse(200, `{"code":0,"data":{"refresh":false}}`), nil
					}
					return grokTestResponse(200, `{"code":0,"data":{"refresh":true,"timestamp":1740000000000}}`), nil
				case strings.HasPrefix(r.URL.String(), "https://www.bilibili.com/correspond/1/"):
					if r.Method != "GET" || len(strings.TrimPrefix(r.URL.Path, "/correspond/1/")) != 256 || sess.Value != "old-session" {
						t.Fatal("wrong correspond request")
					}
					return grokTestResponse(200, `<html><body><div id="1-name">refresh-csrf</div></body></html>`), nil
				case r.URL.String() == biliPassport+"cookie/refresh":
					rotations++
					if r.Method != "POST" || sess.Value != "old-session" || r.PostFormValue("csrf") != "old-csrf" || r.PostFormValue("source") != "main_web" || r.PostFormValue("refresh_csrf") != "refresh-csrf" || r.PostFormValue("refresh_token") != "old-token" {
						t.Fatal("wrong rotation request")
					}
					resp := grokTestResponse(200, `{"code":0,"data":{"status":0,"refresh_token":"new-token"}}`)
					resp.Header.Add("Set-Cookie", "SESSDATA=new-session; Path=/; Secure; HttpOnly")
					resp.Header.Add("Set-Cookie", "DedeUserID=123; Path=/")
					if mode != "incomplete response" {
						resp.Header.Add("Set-Cookie", "bili_jct=new-csrf; Path=/")
					}
					return resp, nil
				case r.URL.String() == "https://api.bilibili.com/x/web-interface/nav":
					if sess.Value != "new-session" || a.LoginInfo != old {
						t.Fatal("session published before verification")
					}
					if mode == "invalid candidate" {
						return grokTestResponse(200, `{"code":-101}`), nil
					}
					if mode == "cannot save" {
						if err := os.Rename("bili_info.dat", "original"); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir("bili_info.dat", 0700); err != nil {
							t.Fatal(err)
						}
					}
					return grokTestResponse(200, `{"code":0,"data":{"isLogin":true,"mid":123}}`), nil
				case r.URL.String() == biliPassport+"confirm/refresh":
					confirms++
					if r.Method != "POST" || sess.Value != "new-session" || r.PostFormValue("csrf") != "new-csrf" || r.PostFormValue("refresh_token") != "old-token" {
						t.Fatal("wrong confirmation request")
					}
					var disk AISummarize
					disk.LoadLoginInfo()
					if disk.LoginInfo.cookie("SESSDATA") != "new-session" || disk.LoginInfo.PendingConfirm != "old-token" || disk.LoginInfo.RefreshToken != "new-token" {
						t.Fatal("confirmation attempted before durable save")
					}
					if mode == "interrupted confirmation" && confirms == 1 {
						return nil, errors.New("network unavailable")
					}
					return grokTestResponse(200, `{"code":0}`), nil
				default:
					t.Fatalf("unexpected route %s", r.URL.Path)
					return nil, nil
				}
			})
			err := a.refreshIfNeeded(t.Context())
			wantConfirms := 1
			switch mode {
			case "success":
				if err != nil {
					t.Fatal(err)
				}
			case "interrupted confirmation":
				if err == nil || a.LoginInfo.cookie("SESSDATA") != "new-session" {
					t.Fatal("missing pending confirmation")
				}
				restarted := &AISummarize{}
				restarted.LoadLoginInfo()
				if err := restarted.refreshIfNeeded(t.Context()); err != nil {
					t.Fatal(err)
				}
				a = restarted
				wantConfirms = 2
			default:
				if err == nil || errors.Is(err, errBiliLoggedOut) || a.LoginInfo != old || confirms != 0 {
					t.Fatalf("failed rotation must preserve original session, err=%v", err)
				}
				if mode != "cannot save" {
					var disk AISummarize
					disk.LoadLoginInfo()
					if disk.LoginInfo.cookie("SESSDATA") != "old-session" {
						t.Fatal("file changed")
					}
				}
				return
			}
			data, err := os.ReadFile("bili_info.dat")
			if err != nil || strings.Contains(string(data), "old-token") || a.LoginInfo.PendingConfirm != "" || a.LoginInfo.RefreshToken != "new-token" || rotations != 1 || confirms != wantConfirms {
				t.Fatalf("final state invalid, rotations=%d confirms=%d err=%v", rotations, confirms, err)
			}
		})
	}
}

func TestBiliLoginSchedule(t *testing.T) {
	previous := base.Config
	base.Config = &base.Configuration{Admin: 123}
	t.Cleanup(func() { base.Config = previous })
	synctest.Test(t, func(t *testing.T) {
		a := &AISummarize{Enabled: true, LoginInfo: testBiliSession(), checkLogin: make(chan struct{}, 1)}
		api := &chatAPI{}
		send := api.session(t)
		ctx, cancel := context.WithCancel(send.Ctx)
		defer cancel()
		send.Ctx = ctx
		var calls []time.Duration
		start := time.Now()
		mockBiliRequests(t, func(r *http.Request) (*http.Response, error) {
			calls = append(calls, time.Since(start))
			if r.URL.String() != biliPassport+"cookie/info" {
				t.Fatalf("unexpected request %s", r.URL.Path)
			}
			switch len(calls) {
			case 1:
				return grokTestResponse(200, `{"code":0,"data":{"refresh":false}}`), nil
			case 2:
				return grokTestResponse(503, ""), nil
			case 3:
				if len(api.sent) != 0 {
					t.Fatal("transient failure must not request a new login")
				}
			case 4:
				if len(api.sent) != 1 {
					t.Fatal("missing admin alert")
				}
			default:
				t.Fatal("unexpected check")
			}
			return grokTestResponse(200, `{"code":-101}`), nil
		})
		time.AfterFunc(49*time.Hour, cancel)
		(&Bili{AiSummarize: a}).Run(send)
		if len(calls) != 4 || calls[0] != 0 || calls[1] != 24*time.Hour || calls[2]-calls[1] != 15*time.Minute || calls[3]-calls[2] != 24*time.Hour {
			t.Fatalf("unexpected check times %v", calls)
		}
		if len(api.sent) != 1 || api.targets[0].GroupID != 0 || api.targets[0].UserID != 123 || !strings.Contains(api.sent[0][0].Text, "/bili_login") {
			t.Fatal("expected one private admin alert")
		}
	})
}

func TestBiliLoginBusy(t *testing.T) {
	a := &AISummarize{Enabled: true, LoginInfo: testBiliSession()}
	a.loggingIn.Store(true)
	mockBiliRequests(t, func(*http.Request) (*http.Response, error) { t.Fatal("concurrent login request"); return nil, nil })
	api := &chatAPI{}
	if a.maintainLogin(api.session(t)) != biliRetryInterval {
		t.Fatal("expected delayed retry")
	}
	a.Login(&bot.Message{UserID: 123, Scene: bot.Friend}, api.session(t))
	if !strings.Contains(api.last(t)[1].Text, "稍后再试") {
		t.Fatal("missing busy notice")
	}
}

func TestBiliSummaryRetry(t *testing.T) {
	for _, mode := range []string{"recover", "repeat", "network failure", "cancel", "unrelated", "logged out"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wbiKeys = WbiKeys{Mixin: "test", lastUpdateTime: time.Now()}
				defer func() { wbiKeys = WbiKeys{} }()
				calls := 0
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				mockBiliRequests(t, func(r *http.Request) (*http.Response, error) {
					if r.URL.Path != "/x/web-interface/view/conclusion/get" {
						t.Fatal("unexpected login request")
					}
					calls++
					if calls > 2 || (calls == 2 && time.Since(start) != time.Second) {
						t.Fatal("unexpected retry")
					}
					switch mode {
					case "recover":
						if calls == 2 {
							return grokTestResponse(200, `{"code":0,"data":{"code":0,"model_result":{"summary":"ok"}}}`), nil
						}
					case "cancel":
						time.AfterFunc(100*time.Millisecond, cancel)
					case "network failure":
						if calls == 2 {
							return nil, errors.New("connection failed")
						}
					case "logged out":
						return grokTestResponse(200, `{"code":-101}`), nil
					case "unrelated":
						return grokTestResponse(200, `{"code":-403}`), nil
					}
					return grokTestResponse(200, `{"code":-504}`), nil
				})
				a := &AISummarize{Enabled: true, checkLogin: make(chan struct{}, 1)}
				msg, lines := a.Summarize(ctx, &VideoData{Aid: "123"}, true)
				if (len(a.checkLogin) != 0) != (mode == "logged out") {
					t.Fatal("only an authentication failure should queue an early session check")
				}
				switch mode {
				case "recover":
					if calls != 2 || msg != "" || len(lines) != 1 || lines[0] != "ok" {
						t.Fatal("retry failed")
					}
				case "repeat", "network failure":
					if calls != 2 || msg != "" || len(lines) != 0 {
						t.Fatal("expected metadata only")
					}
				case "cancel":
					if calls != 1 || time.Since(start) != 100*time.Millisecond {
						t.Fatal("cancellation did not interrupt the retry delay")
					}
				default:
					if calls != 1 || time.Since(start) != 0 {
						t.Fatal("unexpected retry delay")
					}
				}
			})
		})
	}
}
