package plugins

import (
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type chatTestTransport func(*http.Request) (*http.Response, error)

func (f chatTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type chatTestAction struct {
	Action, Echo string
	Params       struct {
		MessageID json.RawMessage       `json:"message_id"`
		Messages  []structs.ForwardNode `json:"messages"`
		Message   []cqcode.ArrayMessage `json:"message"`
	}
}

func readChatTestAction(t *testing.T, send <-chan []byte) chatTestAction {
	t.Helper()
	select {
	case raw := <-send:
		var action chatTestAction
		if err := json.Unmarshal(raw, &action); err != nil {
			t.Fatal(err)
		}
		return action
	default:
		t.Fatal("expected an action")
		return chatTestAction{}
	}
}

func chatTestPlugin(t *testing.T) *ChatAI {
	t.Helper()
	cfg := useChatTestConfig(t)
	cfg.Plugins.ChatAI.UserWhitelist = []int64{200, 201}
	return &ChatAI{
		ChatGPT: &chatai.ChatGPT{}, QWen: &chatai.QWen{Enabled: true, Args: []string{"/q"}, Model: "test"},
		Gemini: &chatai.Gemini{}, Github: &chatai.Github{}, FullArgs: []string{"/q"},
	}
}

func chatTestOrigin() *structs.MessageStruct {
	origin := &structs.MessageStruct{SelfId: 900, MessageType: "group", GroupId: 100, UserId: 200, MessageId: 300, Command: "/q",
		CleanMessage: []cqcode.ArrayMessage{*cqcode.Reply("42"), *cqcode.Text("继续解释")}}
	origin.Sender.Nickname = "本次提问者"
	return origin
}

func chatTestMessageEcho(action chatTestAction, sender int64, content []cqcode.ArrayMessage) *structs.EchoMessageStruct {
	echo := &structs.EchoMessageStruct{Status: "ok", Echo: action.Echo}
	echo.Data.MessageId = 42
	echo.Data.GroupId = 100
	echo.Data.MessageType = "group"
	echo.Data.Sender.UserId = sender
	echo.Data.Sender.Nickname = "引用消息发送者"
	echo.Data.Message = content
	return echo
}

func TestChatAIRejectsExternalForwardBeforeUnpacking(t *testing.T) {
	previous := essentials.HTTPClient
	var calls atomic.Int32
	essentials.HTTPClient = &http.Client{Transport: chatTestTransport(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		t.Fatal("external forward reached the model")
		return nil, nil
	})}
	t.Cleanup(func() { essentials.HTTPClient = previous })
	for _, test := range []struct {
		name    string
		message []cqcode.ArrayMessage
	}{
		{"native", []cqcode.ArrayMessage{{Type: "forward", Data: map[string]any{"id": "external"}}}},
		{"JSON card", []cqcode.ArrayMessage{{Type: "json", Data: map[string]any{"data": `{"app":"com.tencent.multimsg","meta":{"detail":{"resid":"external"}}}`}}}},
		{"invalid ID", []cqcode.ArrayMessage{{Type: "forward", Data: map[string]any{}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			plugin := chatTestPlugin(t)
			send := make(chan []byte, 3)
			plugin.ReceiveMessage(chatTestOrigin(), send)
			lookup := readChatTestAction(t, send)
			if lookup.Action != "get_msg" || string(lookup.Params.MessageID) != "42" {
				t.Fatalf("lookup = %#v", lookup)
			}
			echo := chatTestMessageEcho(lookup, 800, test.message)
			plugin.ReceiveEcho(echo, send)
			reply := readChatTestAction(t, send)
			if reply.Action != "send_msg" || reply.Params.Message[len(reply.Params.Message)-1].Data["text"] != "只支持获取 bot 发出的合并转发" {
				t.Fatalf("external forward was not rejected: %#v", reply)
			}
			plugin.ReceiveEcho(echo, send)
			if len(send) != 0 || len(plugin.replies) != 0 {
				t.Fatal("duplicate echo triggered another action or retained state")
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("model calls = %d, want 0", calls.Load())
	}
}

func TestChatAIBotForwardContextAndReplyOrder(t *testing.T) {
	previous := essentials.HTTPClient
	var calls atomic.Int32
	essentials.HTTPClient = &http.Client{Transport: chatTestTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		var payload struct {
			Input struct {
				Messages []struct{ Role, Content string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		messages := payload.Input.Messages
		if len(messages) != 3 || messages[0].Role != "user" || messages[0].Content != "以前的问题" || messages[1].Role != "assistant" || messages[1].Content != "以前的回答" || messages[2].Role != "user" || messages[2].Content != "继续解释" {
			t.Errorf("context roles and cleaned content = %#v", messages)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"output":{"text":"本次回答"}}`))}, nil
	})}
	t.Cleanup(func() { essentials.HTTPClient = previous })
	for _, kind := range []string{"group", "private"} {
		t.Run(kind, func(t *testing.T) {
			plugin := chatTestPlugin(t)
			origin := chatTestOrigin()
			origin.MessageType = kind
			send := make(chan []byte, 3)
			plugin.ReceiveMessage(origin, send)
			lookup := readChatTestAction(t, send)
			// An async acknowledgement must not consume the lookup.
			plugin.ReceiveEcho(&structs.EchoMessageStruct{Status: "async", Echo: lookup.Echo}, send)
			lookupEcho := chatTestMessageEcho(lookup, 900, []cqcode.ArrayMessage{{Type: "forward", Data: map[string]any{"id": "trusted-resource"}}})
			lookupEcho.Data.MessageType = kind
			plugin.historyTTL = time.Hour
			if err := essentials.OpenDatabase(t.TempDir() + "/cache.db"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { essentials.CloseDatabase() })
			if err := essentials.InitConversations(); err != nil {
				t.Fatal(err)
			}
			nodesToSave := []structs.ForwardNode{
				*essentials.ConstructForwardNode("200", "user", []cqcode.ArrayMessage{*cqcode.Text("以前的问题")}),
				*essentials.ConstructForwardNode("900", "bot", []cqcode.ArrayMessage{*cqcode.Text("[gemini-4-hydrogen] [medium] answer:\n以前的回答")}),
			}
			if err := essentials.SaveConversation(conversationRef(origin, 42), historySnapshot(nodesToSave)); err != nil {
				t.Fatal(err)
			}
			plugin.ReceiveEcho(lookupEcho, send)
			forward := readChatTestAction(t, send)
			t.Cleanup(func() { essentials.TakeCache(forward.Echo) })
			if forward.Action != "send_"+kind+"_forward_msg" || len(forward.Params.Messages) != 4 {
				t.Fatalf("forward = %#v", forward)
			}
			nodes := forward.Params.Messages
			if nodes[0].Data.Uin != "200" || nodes[0].Data.Name != "user" || nodes[0].Data.Content[0].Data["text"] != "以前的问题" || nodes[1].Data.Uin != "900" || nodes[1].Data.Name != "bot" || nodes[1].Data.Content[0].Data["text"] != "[gemini-4-hydrogen] [medium] answer:\n以前的回答" || nodes[2].Data.Content[0].Data["text"] != "继续解释" || nodes[3].Data.Content[0].Data["text"] != "test: 本次回答" {
				t.Fatalf("wrong node order = %#v", nodes)
			}
			assertFlatChatNodes(t, nodes)
			receipt := &structs.EchoMessageStruct{Echo: forward.Echo, Status: "ok"}
			receipt.Data.MessageId = 43
			plugin.ReceiveEcho(receipt, send)
			history, err := plugin.restoreConversation(origin, 43)
			if err != nil || history == nil || len(history.turns) != 4 {
				t.Fatalf("saved history: %#v, %v", history, err)
			}
			other := *origin
			other.UserId++
			other.GroupId++
			if data, err := plugin.restoreConversation(&other, 43); err != nil || data != nil {
				t.Fatal("conversation leaked across peers")
			}
			plugin.ReceiveEcho(receipt, send)
			if len(send) != 0 {
				t.Fatal("duplicate or nested forward caused an extra API call")
			}
		})
	}
	if calls.Load() != 2 {
		t.Fatalf("model calls = %d, want 2", calls.Load())
	}
}

func TestChatAIReplyLookupIsolationAndExpiry(t *testing.T) {
	plugin := chatTestPlugin(t)
	send := make(chan []byte, 4)
	for _, id := range []int64{200, 201} {
		origin := chatTestOrigin()
		origin.UserId = id
		plugin.ReceiveMessage(origin, send)
	}
	first, second := readChatTestAction(t, send), readChatTestAction(t, send)
	if first.Echo == second.Echo {
		t.Fatal("lookup echoes collided")
	}
	pending := plugin.replies[first.Echo]
	pending.expires = time.Now().Add(-time.Second)
	plugin.replies[first.Echo] = pending
	plugin.ReceiveEcho(chatTestMessageEcho(first, 900, nil), send)
	if len(send) != 0 || len(plugin.replies) != 1 {
		t.Fatal("expired request was executed")
	}
	badID := chatTestMessageEcho(second, 900, []cqcode.ArrayMessage{{Type: "forward", Data: map[string]any{"id": "wrong-message"}}})
	badID.Data.MessageId = 43
	plugin.ReceiveEcho(badID, send)
	if action := readChatTestAction(t, send); action.Action != "send_msg" {
		t.Fatal("mismatched message ID was unpacked")
	}
}

func TestChatAIImageForwardFallbackPreservesImages(t *testing.T) {
	plugin := &ChatAI{groupForward: true, panGu: true}
	send := make(chan []byte, 2)
	plugin.sendChatResponse(chatTestOrigin(), []string{"回答", "base64://YWJj"}, send)
	forward := readChatTestAction(t, send)
	if nodes := forward.Params.Messages; nodes[len(nodes)-1].Data.Content[0].Type != "image" || nodes[len(nodes)-1].Data.Content[0].Data["file"] != "base64://YWJj" {
		t.Fatalf("image changed during forwarding: %#v", nodes)
	}
	plugin.ReceiveEcho(&structs.EchoMessageStruct{Echo: forward.Echo, Status: "failed", Retcode: 1200}, send)
	reply := readChatTestAction(t, send)
	image := reply.Params.Message[len(reply.Params.Message)-1]
	if reply.Action != "send_msg" || image.Type != "image" || image.Data["file"] != "base64://YWJj" {
		t.Fatalf("image changed during fallback: %#v", reply)
	}
}

func assertFlatChatNodes(t *testing.T, nodes []structs.ForwardNode) {
	t.Helper()
	for _, node := range nodes {
		for _, segment := range node.Data.Content {
			_, card := chatForwardCard([]cqcode.ArrayMessage{segment})
			if segment.Type == "forward" || segment.Type == "node" || card {
				t.Fatalf("outgoing conversation still contains nested records: %#v", nodes)
			}
		}
	}
}

func TestHistorySnapshotOnlyStoresText(t *testing.T) {
	node := essentials.ConstructForwardNode("42", "author", []cqcode.ArrayMessage{
		*cqcode.Text("prompt"), *cqcode.Image("base64://private"), *cqcode.Image("https://example.com/token"), *cqcode.At("999"),
	})
	snapshot := historySnapshot([]structs.ForwardNode{*node})
	if string(snapshot) != `[{"Sender":42,"Name":"author","Text":"prompt"}]` {
		t.Errorf("unexpected snapshot %s", snapshot)
	}
	node.Data.Content = []cqcode.ArrayMessage{*cqcode.Text(strings.Repeat("x", maxChatForwardBytes))}
	if historySnapshot([]structs.ForwardNode{*node}) != nil {
		t.Fatal("saved oversized conversation")
	}
}

func TestUnconfirmedForwardDoesNotResend(t *testing.T) {
	plugin := chatTestPlugin(t)
	send := make(chan []byte, 2)
	const key = "geminiforward|100|unknown"
	essentials.SetCache(key, essentials.EchoCache{Value: *chatTestOrigin(), FallbackText: "duplicate"})
	plugin.ReceiveEcho(&structs.EchoMessageStruct{Echo: key, Status: "unknown"}, send)
	plugin.ReceiveEcho(&structs.EchoMessageStruct{Echo: key, Status: "failed"}, send)
	if len(send) != 0 {
		t.Fatal("resent an unconfirmed forward")
	}
}
