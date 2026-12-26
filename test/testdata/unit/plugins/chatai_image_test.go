package plugins

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"MacArthurGo/internal/adapter/milky"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"google.golang.org/genai"
)

func TestGeminiHighDemandReply(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"code":503,"message":"This model is currently experiencing high demand. Spikes in demand are usually temporary. Please try again later.","status":"UNAVAILABLE"}}`)
	}))
	defer server.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	for _, cmd := range []string{"/gh", "/gn", "/image"} {
		t.Run(cmd, func(t *testing.T) {
			plugin := chatTestPlugin(t)
			plugin.groupForward = true
			plugin.Gemini = &chatai.Gemini{Enabled: true, ApiKey: "test", ArgsMap: map[string]string{"flash": "/gh", "pro": "/gn", "image": "/image"}}
			plugin.FullArgs = []string{cmd}
			m := &bot.Message{SelfID: 900, Scene: bot.Group, GroupID: 100, UserID: 200, Seq: 42, Segments: []bot.Segment{bot.Text(cmd + " hello")}}
			m.Parse()
			api := &chatAPI{}
			plugin.ReceiveMessage(m, api.session(t))
			parts := api.last(t)
			if len(api.sent) != 1 || len(parts) != 2 || parts[0].Type != bot.ReplyKind || parts[0].Seq != 42 || parts[1].Text != "当前模型由于高负载暂时不可用，请稍后再试或更换模型。" {
				t.Fatalf("expected a single quoted notice, got %+v", api.sent)
			}
		})
	}
	if geminiHighDemand(genai.APIError{Code: 503, Status: "UNAVAILABLE", Message: "Service unavailable"}) {
		t.Fatal("unrelated 503 treated as high demand")
	}
}

func TestImageFollowup(t *testing.T) {
	plugin := chatTestPlugin(t)
	plugin.groupForward, plugin.historyTTL = true, time.Hour
	plugin.Gemini = &chatai.Gemini{Enabled: true, ApiKey: "test", ArgsMap: map[string]string{"flash": "/gh", "pro": "/gn"}}
	plugin.FullArgs = []string{"/gh", "/gn"}
	if err := essentials.OpenDatabase(t.TempDir() + "/cache.db"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { essentials.CloseDatabase() })
	if err := essentials.InitConversations(); err != nil {
		t.Fatal(err)
	}

	const encoded = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a6l0AAAAASUVORK5CYII="
	png, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	type node struct {
		ID       int64  `json:"user_id"`
		Name     string `json:"sender_name"`
		Segments []struct {
			Type string
			Data struct{ URI, Text string }
		}
	}
	const question = "按照每年10月更新一代Intel桌面CPU的惯例，为什么ultra 300一直没有出"
	const followup = "high school 的意思是什么"
	var reactions, lookups, calls, sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/send_group_message_reaction":
			var req map[string]any
			n := reactions.Add(1)
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req["group_id"] != float64(100) || req["message_seq"] != float64(41+2*n) || req["reaction_type"] != "emoji" || req["reaction"] != "128064" || req["is_add"] != true || calls.Load() != n-1 {
				t.Errorf("unexpected reaction: %v %v", req, err)
			}
			if n == 1 {
				fmt.Fprint(w, `{"status":"failed","retcode":100,"message":"unsupported"}`)
				return
			}
			fmt.Fprint(w, `{"status":"ok","retcode":0,"data":{}}`)
		case r.URL.Path == "/api/get_message":
			var ref bot.Ref
			if err := json.NewDecoder(r.Body).Decode(&ref); err != nil || ref.Scene != bot.Group || ref.Peer != 100 {
				t.Errorf("invalid lookup: %+v, %v", ref, err)
				return
			}
			switch ref.Seq {
			case 42:
				fmt.Fprintf(w, `{"status":"ok","retcode":0,"data":{"message":{"message_scene":"group","peer_id":100,"sender_id":101,"message_seq":42,"group_member":{"card":"A"},"segments":[{"type":"image","data":{"resource_id":"private-id","temp_url":"http://%s/image/%d"}}]}}}`, r.Host, lookups.Add(1))
			case 44:
				fmt.Fprint(w, `{"status":"ok","retcode":0,"data":{"message":{"message_scene":"group","peer_id":100,"sender_id":900,"message_seq":44,"segments":[{"type":"forward","data":{"forward_id":"bot"}}]}}}`)
			default:
				t.Errorf("unexpected lookup: %+v", ref)
			}
		case r.URL.Path == "/image/1" || r.URL.Path == "/image/2":
			if r.URL.Path != fmt.Sprintf("/image/%d", calls.Load()+1) {
				t.Error("reused stale URL")
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(png)
		case strings.HasSuffix(r.URL.Path, ":generateContent"):
			n := calls.Add(1)
			var req struct{ Contents []genai.Content }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			c := req.Contents
			if len(c) != int(2*n) || c[0].Role != "user" || len(c[0].Parts) != 1 || c[0].Parts[0].InlineData == nil {
				t.Errorf("Gemini request %d: missing A's image, got %d turns", n, len(c))
			} else {
				img := c[0].Parts[0].InlineData
				if img.MIMEType != "image/png" || !bytes.Equal(img.Data, png) {
					t.Errorf("request %d: wrong image bytes or MIME type", n)
				}
				for i, turn := range c[1:] {
					if turn.Role != []string{"user", "model", "user"}[i] || len(turn.Parts) != 1 || turn.Parts[0].Text != []string{question, "answer1", followup}[i] {
						t.Errorf("request %d: unexpected turn %d: %+v", n, i+1, turn)
					}
				}
			}
			fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"answer%d"}]}}]}`, n)
		case r.URL.Path == "/api/send_group_message":
			n := sends.Add(1)
			var req struct {
				Message []struct {
					Type string
					Data struct{ Messages []node }
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Message) != 1 || req.Message[0].Type != "forward" {
				t.Errorf("invalid forward: %+v %v", req, err)
				return
			}
			nodes := req.Message[0].Data.Messages
			if len(nodes) != int(2*n+1) || nodes[0].ID != 101 || nodes[0].Name != "A" || len(nodes[0].Segments) != 1 || nodes[0].Segments[0].Type != "image" || nodes[0].Segments[0].Data.URI != fmt.Sprintf("http://%s/image/%d", r.Host, n) {
				t.Errorf("forward %d: missing A's image: %+v", n, nodes)
			} else {
				want := []string{question, "[gemini-4-helium] [high] answer:\nanswer1", followup, "[gemini-4-neon] [xhigh] answer:\nanswer2"}
				for i, node := range nodes[1:] {
					if node.ID != []int64{200, 900, 201, 900}[i] || len(node.Segments) != 1 {
						t.Errorf("forward %d: unexpected node %d: %+v", n, i+1, node)
						continue
					}
					text := node.Segments[0].Data.Text
					if i%2 == 1 {
						if !elapsedPrefix.MatchString(text) {
							t.Errorf("forward %d: missing API time in %q", n, text)
						}
						text = elapsedPrefix.ReplaceAllString(text, "")
					}
					if text != want[i] {
						t.Errorf("forward %d: got %q, want %q", n, text, want[i])
					}
				}
			}
			fmt.Fprintf(w, `{"status":"ok","retcode":0,"data":{"message_seq":%d,"time":123}}`, 42+2*n)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	send := bot.Session{Ctx: t.Context(), API: milky.New(server.URL, "")}
	for i, q := range []string{"/gh high " + question, "/gn xhigh " + followup} {
		seq := int64(43 + 2*i)
		m := &bot.Message{SelfID: 900, Scene: bot.Group, GroupID: 100, UserID: int64(200 + i), Seq: seq, Segments: []bot.Segment{bot.Reply(seq - 1), bot.Text(q)}}
		m.Parse()
		raw := m.Args[1].Text
		plugin.ReceiveMessage(m, send)
		if m.Args[1].Text != raw || m.Segments[1].Text != q {
			t.Fatal("effort parsing mutated the incoming message")
		}
		data, err := essentials.LoadConversation(conversationRef(m, seq+1), time.Hour)
		if err != nil || len(data) == 0 || bytes.Contains(data, []byte(server.URL)) || bytes.Contains(data, []byte("private-id")) || bytes.Contains(data, []byte(encoded)) {
			t.Fatalf("invalid snapshot: %s, %v", data, err)
		}
		var turns []savedTurn
		if err := json.Unmarshal(data, &turns); err != nil || len(turns) == 0 || turns[0].SourceSeq != 42 || len(turns[0].Parts) != 1 || !turns[0].Parts[0].Image {
			t.Fatalf("forward %d lost the original reference: %s", seq+1, data)
		}
		if len(turns) != 3+2*i || turns[1+2*i].Text != []string{question, followup}[i] {
			t.Fatalf("unexpected saved question: %s", data)
		}
	}
	if reactions.Load() != 2 {
		t.Fatal("missing group reaction")
	}
	if calls.Load() != 2 || sends.Load() != 2 || lookups.Load() != 2 {
		t.Fatalf("model calls %d, forwards %d, source lookups %d", calls.Load(), sends.Load(), lookups.Load())
	}
}

func TestImageFollowupMixedContent(t *testing.T) {
	origin := chatTestOrigin()
	node := bot.Node{SourceSeq: 40, UserID: 200, Name: "B", Segments: []bot.Segment{
		bot.Text("first"), bot.Image("https://old/1"), bot.Text("second"), bot.Image("https://old/2"),
	}}
	data := historySnapshot([]bot.Node{node})
	var turns []savedTurn
	if err := json.Unmarshal(data, &turns); err != nil || len(turns) != 1 || bytes.Contains(data, []byte("https://")) {
		t.Fatalf("snapshot: %s, %v", data, err)
	}
	source := bot.Message{Scene: bot.Group, GroupID: 100, Seq: 40, UserID: 200, Segments: []bot.Segment{
		bot.Reply(30), bot.Text("/gh first"), bot.Image("https://new/1"), bot.Text("second"), bot.Image("https://new/2"),
	}}
	api := &chatAPI{source: source}
	got, err := turns[0].restoreContent(origin, api.session(t))
	want := []bot.Segment{bot.Text("first"), bot.Image("https://new/1"), bot.Text("second"), bot.Image("https://new/2")}
	if err != nil || !reflect.DeepEqual(got, want) || len(api.refs) != 1 || api.refs[0] != origin.Reference(40) {
		t.Fatalf("restored content: %+v, lookup: %+v, %v", got, api.refs, err)
	}
	for name, change := range map[string]func(*bot.Message){
		"removed":        func(m *bot.Message) { *m = bot.Message{} },
		"wrong group":    func(m *bot.Message) { m.GroupID++ },
		"wrong sender":   func(m *bot.Message) { m.UserID++ },
		"wrong sequence": func(m *bot.Message) { m.Seq++ },
		"missing image":  func(m *bot.Message) { m.Segments = m.Segments[:4] },
		"extra image":    func(m *bot.Message) { m.Segments = append(m.Segments, bot.Image("https://new/3")) },
	} {
		t.Run(name, func(t *testing.T) {
			api := &chatAPI{source: source}
			change(&api.source)
			if content, err := turns[0].restoreContent(origin, api.session(t)); !errors.Is(err, errChatImageUnavailable) || content != nil {
				t.Fatalf("accepted invalid image source: %+v, %v", content, err)
			}
		})
	}
}

func TestImageFollowupDownloadFailure(t *testing.T) {
	plugin := chatTestPlugin(t)
	plugin.Gemini = &chatai.Gemini{Enabled: true, ApiKey: "test", ArgsMap: map[string]string{"flash": "/gh"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/expired":
			http.Error(w, "expired", http.StatusForbidden)
		case "/invalid":
			fmt.Fprint(w, "not an image")
		default:
			t.Errorf("sent incomplete request to %s", r.URL.Path)
		}
	}))
	defer server.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	for _, path := range []string{"/expired", "/invalid"} {
		api := &chatAPI{}
		origin := chatTestOrigin()
		origin.Command = "/gh"
		quote := &chatQuote{forwarded: true, turns: []chatai.Turn{{Role: chatai.RoleUser, Content: []bot.Segment{bot.Image(server.URL + path)}}}}
		plugin.answerMessage(origin, quote, api.session(t))
		parts := api.last(t)
		if len(parts) != 2 || parts[0].Type != bot.ReplyKind || !strings.Contains(parts[1].Text, "重新发送图片") {
			t.Fatalf("unexpected response: %+v", parts)
		}
	}
}
