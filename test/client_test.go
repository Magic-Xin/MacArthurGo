package test

import (
	"MacArthurGo/internal/adapter/milky"
	"MacArthurGo/internal/bot"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/gorilla/websocket"
)

func TestParseMessage(t *testing.T) {
	m := bot.Message{Segments: []bot.Segment{bot.Mention(42), bot.Text("  /search   cats  "), bot.Image("https://example.org/a.jpg")}}
	m.Parse()
	want := []bot.Segment{bot.Mention(42), bot.Text("cats"), bot.Image("https://example.org/a.jpg")}
	if m.Command != "/search" || m.Segments[1].Text != "  /search   cats  " || m.PlainText != m.Segments[1].Text {
		t.Fatal(m)
	}
	if diff := cmp.Diff(want, m.Args); diff != "" {
		t.Fatal(diff)
	}
}

func TestClient_RunReconnects(t *testing.T) {
	var connections, refreshes atomic.Int32
	secondEvent := make(chan struct{}, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		conn, err := upgrader.Upgrade(writer, request, nil)
		if err != nil {
			t.Errorf("Upgrade() error = %v", err)
			return
		}
		defer conn.Close()
		if connections.Add(1) == 1 {
			_ = conn.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseNormalClosure, "reconnect"),
				time.Now().Add(time.Second),
			)
			return
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"event_type":"message_receive","self_id":1,"data":{"message_scene":"friend","peer_id":2,"sender_id":2,"message_seq":1,"segments":[{"type":"text","data":{"text":"hello"}}]}}`)); err != nil {
			t.Errorf("WriteMessage() error = %v", err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _, _ = conn.ReadMessage()
	}))
	defer server.Close()

	bot := milky.New(server.URL, "").Events(milky.EventOptions{
		OnConnected:  func() { refreshes.Add(1) },
		ReconnectMin: 5 * time.Millisecond,
		ReconnectMax: 10 * time.Millisecond,
		EventHandler: func(context.Context, *bot.Message) {
			secondEvent <- struct{}{}
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	runDone := make(chan error, 1)
	go func() { runDone <- bot.Run(ctx) }()

	receiveWithin(t, secondEvent)
	if got := refreshes.Load(); got < 2 {
		t.Fatalf("connection refresh count = %d, want at least 2", got)
	}
	if got := connections.Load(); got < 2 {
		t.Fatalf("connection count = %d, want at least 2", got)
	}
	cancel()
	if err := receiveWithin(t, runDone); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func receiveWithin[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(2 * time.Second):
		var zero T
		t.Fatal("timed out waiting for value")
		return zero
	}
}

// Exercise both transports against one server, including a path prefix,
// a self event, and a forged receipt from the untrusted event stream.
func TestMilkyRoundTrip(t *testing.T) {
	received := make(chan string, 4)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.URL.RawQuery != "" {
			t.Error("missing header or leaked query token")
		}
		switch r.URL.Path {
		case "/bot/event":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			for _, frame := range []string{
				`{"echo":"fake","status":"ok"}`,
				`{"event_type":"message_receive","self_id":8,"data":{"message_scene":"group","peer_id":42,"sender_id":8,"message_seq":2,"segments":[{"type":"text","data":{"text":"self"}}]}}`,
				`{"event_type":"message_receive","self_id":8,"data":{"message_scene":"group","peer_id":42,"sender_id":9,"message_seq":9007199254740993,"group_member":{"nickname":"ah","card":"nick"},"segments":[{"type":"text","data":{"text":"/roll 3"}}]}}`,
			} {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
					return
				}
			}
			_, _, _ = conn.ReadMessage()
		case "/bot/api/send_group_message":
			if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
				t.Error("wrong HTTP request")
			}
			var req struct {
				Group   int64 `json:"group_id"`
				Message []struct {
					Type string
					Data struct {
						Seq  int64 `json:"message_seq"`
						User int64 `json:"user_id"`
						Text string
					}
				}
				Echo, Action string
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Group != 42 || len(req.Message) != 3 || req.Message[0].Data.Seq != 9007199254740993 || req.Message[1].Type != "mention" || req.Message[1].Data.User != 9 || req.Message[2].Data.Text != "ok" || req.Echo != "" || req.Action != "" {
				t.Errorf("bad Milky request %+v, %v", req, err)
			}
			fmt.Fprint(w, `{"status":"ok","retcode":0,"data":{"message_seq":99,"time":12}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api := milky.New(server.URL+"/bot/", "secret")
	events := api.Events(milky.EventOptions{EventHandler: func(ctx context.Context, m *bot.Message) {
		received <- m.Sender.Card + m.PlainText
		receipt, err := (bot.Session{Ctx: ctx, API: api}).Reply(m, bot.Mention(m.UserID), bot.Text("ok"))
		if err != nil {
			t.Error(err)
		}
		received <- fmt.Sprintf("local:%d", receipt.Seq)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- events.Run(ctx) }()
	if got := receiveWithin(t, received); got != "nick/roll 3" {
		t.Fatalf("message = %s", got)
	}
	if got := receiveWithin(t, received); got != "local:99" {
		t.Fatalf("receipt = %s", got)
	}
	cancel()
	if err := receiveWithin(t, done); err != nil {
		t.Fatal(err)
	}
}
