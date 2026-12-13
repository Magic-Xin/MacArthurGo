package test

import (
	"MacArthurGo/base"
	botclient "MacArthurGo/client"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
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

type echoRecorder struct {
	messages atomic.Int64
	echoes   atomic.Int64
	groupID  atomic.Int64
}

func (r *echoRecorder) ReceiveMessage(*structs.MessageStruct, chan<- []byte) {
	r.messages.Add(1)
}

func (r *echoRecorder) ReceiveEcho(message *structs.EchoMessageStruct, send chan<- []byte) {
	if message.Echo != "groupList" {
		return
	}
	r.echoes.Add(1)
	if len(message.DataArray) > 0 {
		r.groupID.Store(message.DataArray[0].GroupId)
	}
	send <- []byte("group-list-received")
}

func TestCleanMessage_Scenarios(t *testing.T) {
	tests := []struct {
		name        string
		message     []cqcode.ArrayMessage
		wantCommand string
		want        []cqcode.ArrayMessage
	}{
		{
			name:        "plain text is preserved",
			message:     []cqcode.ArrayMessage{{Type: "text", Data: map[string]any{"text": "hello world"}}},
			wantCommand: "",
			want:        []cqcode.ArrayMessage{{Type: "text", Data: map[string]any{"text": "hello world"}}},
		},
		{
			name: "leading command is removed from text",
			message: []cqcode.ArrayMessage{
				{Type: "at", Data: map[string]any{"qq": "42"}},
				{Type: "text", Data: map[string]any{"text": "  /search   cats  "}},
				{Type: "image", Data: map[string]any{"file": "image.jpg"}},
			},
			wantCommand: "/search",
			want: []cqcode.ArrayMessage{
				{Type: "at", Data: map[string]any{"qq": "42"}},
				{Type: "text", Data: map[string]any{"text": "cats"}},
				{Type: "image", Data: map[string]any{"file": "image.jpg"}},
			},
		},
		{
			name:        "non-string text is preserved",
			message:     []cqcode.ArrayMessage{{Type: "text", Data: map[string]any{"text": 7}}},
			wantCommand: "",
			want:        []cqcode.ArrayMessage{{Type: "text", Data: map[string]any{"text": 7}}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, command := botclient.CleanMessage(test.message)
			if command != test.wantCommand {
				t.Fatalf("command = %q, want %q", command, test.wantCommand)
			}
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Fatalf("CleanMessage() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCleanMessage_DoesNotMutateInput(t *testing.T) {
	message := []cqcode.ArrayMessage{{Type: "text", Data: map[string]any{"text": "/roll 10"}}}
	botclient.CleanMessage(message)
	if got := message[0].Data["text"]; got != "/roll 10" {
		t.Fatalf("input text mutated to %q", got)
	}
}

func TestMessageFactory_ReturnsAfterDispatch(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		done <- botclient.MessageFactory(
			[]byte(`{"message_type":"private","user_id":42,"message":[{"type":"text","data":{"text":"hello"}}]}`),
			make(chan []byte, 1),
		)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("MessageFactory did not return after plugin dispatch")
	}
}

func TestMessageFactory_DebugModeStillDispatchesActionEcho(t *testing.T) {
	oldConfig := base.Config
	base.Config = &base.Configuration{Debug: true, Admin: 649362775}
	t.Cleanup(func() { base.Config = oldConfig })

	recorder := &echoRecorder{}
	plugin := &essentials.Plugin{
		Name:    fmt.Sprintf("test-action-echo-%p", recorder),
		Enabled: true,
		Handler: recorder,
	}
	if err := essentials.Register(plugin); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	send := make(chan []byte, 1)
	payload := []byte(`{"status":"ok","retcode":0,"data":[{"group_id":790252716,"group_name":"test","member_count":93,"max_member_count":200}],"message":"","wording":"","echo":"groupList","stream":"normal-action"}`)
	if err := botclient.MessageFactory(payload, send); err != nil {
		t.Fatalf("MessageFactory() error = %v", err)
	}

	if got := recorder.messages.Load(); got != 0 {
		t.Fatalf("action response dispatched as %d user messages, want 0", got)
	}
	if got := recorder.echoes.Load(); got != 1 {
		t.Fatalf("action echoes dispatched = %d, want 1", got)
	}
	if got := recorder.groupID.Load(); got != 790252716 {
		t.Fatalf("decoded group id = %d, want 790252716", got)
	}
	if message := receiveWithin(t, send); string(message) != "group-list-received" {
		t.Fatalf("echo side effect = %q", message)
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

	bot := botclient.New(botclient.Options{
		Address:      server.URL,
		Workers:      1,
		OnConnected:  func() { refreshes.Add(1) },
		ReconnectMin: 5 * time.Millisecond,
		ReconnectMax: 10 * time.Millisecond,
		EventHandler: func([]byte, chan<- []byte) error {
			secondEvent <- struct{}{}
			return nil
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
	bot := botclient.New(botclient.Options{Address: server.URL + "/bot/", AuthToken: "secret", Workers: 1, EventHandler: func(b []byte, send chan<- []byte) error {
		var msg structs.MessageStruct
		if err := json.Unmarshal(b, &msg); err != nil {
			return err
		}
		if msg.Echo != "" {
			var receipt structs.EchoMessageStruct
			if err := json.Unmarshal(b, &receipt); err != nil {
				return err
			}
			received <- fmt.Sprintf("%s:%d", msg.Echo, receipt.Data.MessageId)
		} else {
			received <- msg.Sender.Card + msg.RawMessage
			send <- essentials.SendMsg(&msg, "ok", nil, true, true, "local")
		}
		return nil
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- bot.Run(ctx) }()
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
