package test

import (
	"MacArthurGo/internal/adapter/milky"
	"MacArthurGo/internal/bot"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func milkyServer(t *testing.T, handler http.HandlerFunc) *milky.Client {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return milky.New(s.URL, "")
}

func TestMilkyReferenceScope(t *testing.T) {
	want := bot.Ref{Scene: "group", Peer: 123, Seq: 9007199254740993}
	api := milkyServer(t, func(w http.ResponseWriter, r *http.Request) {
		var ref bot.Ref
		if r.URL.Path != "/api/get_message" || json.NewDecoder(r.Body).Decode(&ref) != nil || ref != want {
			t.Errorf("bad reference request: %s %+v", r.URL.Path, ref)
		}
		fmt.Fprint(w, `{"status":"ok","retcode":0,"data":{"message":{"message_scene":"group","peer_id":456,"message_seq":9007199254740993,"sender_id":1}}}`)
	})
	if _, err := api.GetMessage(t.Context(), want); err == nil {
		t.Fatal("accepted a message from another group")
	}
}

func TestMilkyGroupHistory(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		valid      bool
	}{
		{"gap", `{"messages":[],"next_message_seq":9}`, true},
		{"last", `{"messages":[{"message_scene":"group","peer_id":1,"message_seq":8,"sender_id":5}]}`, true},
		{"wrong group", `{"messages":[{"message_scene":"group","peer_id":2,"message_seq":8}]}`, false},
		{"wrong scene", `{"messages":[{"message_scene":"friend","peer_id":1,"message_seq":8}]}`, false},
		{"stuck cursor", `{"messages":[],"next_message_seq":10}`, false},
		{"missing messages", `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := milkyServer(t, func(w http.ResponseWriter, r *http.Request) {
				var p struct {
					Scene  string `json:"message_scene"`
					Group  int64  `json:"peer_id"`
					Cursor int64  `json:"start_message_seq"`
					Limit  int
				}
				if r.URL.Path != "/api/get_history_messages" || json.NewDecoder(r.Body).Decode(&p) != nil || p.Scene != "group" || p.Group != 1 || p.Cursor != 10 || p.Limit != 30 {
					t.Errorf("wrong history query: %+v", p)
				}
				fmt.Fprintf(w, `{"status":"ok","retcode":0,"data":%s}`, tc.data)
			})
			page, err := api.GroupHistory(t.Context(), 1, 10, 30)
			if (err == nil) != tc.valid {
				t.Fatalf("page=%+v err=%v", page, err)
			}
		})
	}
}

func TestMilkySendFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		rejected   bool
	}{
		{"rejection", `{"status":"failed","retcode":123,"message":"refused"}`, true},
		{"incomplete", `{"status":"ok","data":{"message_seq":42}}`, false},
		{"missing sequence", `{"status":"ok","retcode":0,"data":{}}`, false},
		{"truncated", `{"status":`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := milkyServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/send_private_message" {
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
				fmt.Fprint(w, tc.body)
			})
			var rejection *bot.Rejection
			_, err := api.Send(t.Context(), bot.Target{UserID: 42}, []bot.Segment{bot.Text("hello")})
			if err == nil || errors.As(err, &rejection) != tc.rejected {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	api := milkyServer(t, func(http.ResponseWriter, *http.Request) { t.Error("canceled request reached server") })
	if _, err := api.Login(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled login: %v", err)
	}
}

func TestMilkyUploadFile(t *testing.T) {
	for _, tc := range []struct {
		scene  string
		target bot.Target
	}{
		{"group", bot.Target{GroupID: 123}},
		{"private", bot.Target{UserID: 456}},
	} {
		t.Run(tc.scene, func(t *testing.T) {
			api := milkyServer(t, func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					bot.Target
					URI  string `json:"file_uri"`
					Name string `json:"file_name"`
				}
				if r.URL.Path != "/api/upload_"+tc.scene+"_file" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Target != tc.target || req.URI != "file:///shared/job%201/a%23b.pdf" || req.Name != "book.pdf" {
					t.Errorf("unexpected file request: %s %+v", r.URL.Path, req)
				}
				fmt.Fprint(w, `{"status":"ok","retcode":0,"data":{}}`)
			})
			if err := api.UploadFile(t.Context(), tc.target, "/shared/job 1/a#b.pdf", "book.pdf"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMilkyForwardPayload(t *testing.T) {
	api := milkyServer(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Group   int64 `json:"group_id"`
			Message []struct {
				Type string
				Data struct {
					Messages []struct {
						ID       int64  `json:"user_id"`
						Name     string `json:"sender_name"`
						Segments []struct {
							Type string
							Data struct{ Text, URI string }
						}
					}
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/api/send_group_message" || req.Group != 77 || len(req.Message) != 1 || req.Message[0].Type != "forward" {
			t.Error(req)
			return
		}
		nodes := req.Message[0].Data.Messages
		if len(nodes) != 2 || nodes[0].ID != 9007199254740993 || nodes[0].Name != "user" || nodes[0].Segments[0].Data.Text != "hello" || nodes[1].Segments[0].Data.URI != "base64://YWJj" {
			t.Error(nodes)
		}
		fmt.Fprint(w, `{"status":"ok","retcode":0,"data":{"message_seq":100,"time":22}}`)
	})
	send := bot.Session{Ctx: t.Context(), API: api}
	receipt, err := send.Forward(&bot.Message{Scene: bot.Group, GroupID: 77}, []bot.Node{
		{UserID: 9007199254740993, Name: "user", Segments: []bot.Segment{bot.Text("hello")}},
		{UserID: 3, Name: "assistant", Segments: []bot.Segment{bot.Image("base64://YWJj")}},
	})
	if err != nil || receipt.Seq != 100 {
		t.Fatalf("receipt=%+v error=%v", receipt, err)
	}
}

func TestMilkyHistoryContent(t *testing.T) {
	api := milkyServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"ok","retcode":0,"data":{"messages":[{"message_scene":"group","peer_id":77,"message_seq":33,"sender_id":21,"group_member":{"card":"Tom"},"segments":[{"type":"text","data":{"text":"hello"}},{"type":"image","data":{"temp_url":"https://example.org/a.png"}},{"type":"reply","data":{"message_seq":32}}]}],"next_message_seq":30}}`)
	})
	page, err := api.GroupHistory(t.Context(), 77, 0, 30)
	if err != nil || page.Next == nil || *page.Next != 30 || len(page.Messages) != 1 {
		t.Fatalf("page=%+v, err=%v", page, err)
	}
	m := page.Messages[0]
	if m.Sender.Card != "Tom" || m.UserID != 21 || len(m.Segments) != 3 || m.Segments[0].Text != "hello" || m.Segments[1].URI == "" || m.Segments[2].Seq != 32 {
		t.Fatal(m)
	}
}
