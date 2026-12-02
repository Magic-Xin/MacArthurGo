package plugins

import (
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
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
			plugin.ReceiveEcho(lookupEcho, send)
			unpack := readChatTestAction(t, send)
			if unpack.Action != "get_forward_msg" || string(unpack.Params.MessageID) != `"trusted-resource"` {
				t.Fatalf("unpack = %#v", unpack)
			}
			data := json.RawMessage(`{"messages":[{"sender":{"user_id":200,"nickname":"user"},"content":[{"type":"text","data":{"text":"以前的问题"}}]},{"sender":{"user_id":900,"nickname":"bot"},"message":[{"type":"text","data":{"text":"[gemini-4-hydrogen] [medium] answer:\n以前的回答"}}]}]}`)
			answer := &structs.EchoMessageStruct{Status: "ok", Echo: unpack.Echo, RawData: data}
			plugin.ReceiveEcho(answer, send)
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
			// The next request reads all four records directly, without nested IDs.
			roundTrip := chatForwardPayload(t, nodes)
			history, err := chatForwardContent(roundTrip, 900, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(history.sources) != 4 || len(history.turns) != 4 {
				t.Fatalf("lost conversation on the next quote: %#v", history)
			}
			plugin.ReceiveEcho(answer, send)
			if len(send) != 0 {
				t.Fatal("duplicate or nested forward caused an extra API call")
			}
		})
	}
	if calls.Load() != 2 {
		t.Fatalf("model calls = %d, want 2", calls.Load())
	}
}

func TestChatAIForwardBounds(t *testing.T) {
	encode := func(items []cqcode.ArrayMessage, count int) json.RawMessage {
		var messages []map[string]any
		for range count {
			messages = append(messages, map[string]any{"content": items})
		}
		raw, err := json.Marshal(map[string]any{"messages": messages})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	deep := []cqcode.ArrayMessage{*cqcode.Text("deep")}
	for range 6 {
		deep = []cqcode.ArrayMessage{{Type: "node", Data: map[string]any{"content": deep}}}
	}
	for _, test := range []struct {
		name string
		raw  json.RawMessage
	}{
		{"too many messages", encode([]cqcode.ArrayMessage{*cqcode.Text("x")}, 101)},
		{"too deep", encode(deep, 1)},
		{"too large", encode([]cqcode.ArrayMessage{*cqcode.Text(strings.Repeat("x", maxChatForwardBytes))}, 1)},
		{"too many segments", encode(make([]cqcode.ArrayMessage, 1001), 1)},
		{"malformed", json.RawMessage(`{"messages":`)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := chatForwardContent(test.raw, 900, nil, ""); err == nil {
				t.Fatal("unsafe forward accepted")
			}
		})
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

func TestChatAIForwardRolesUseSenderIDsIncludingInlineNodes(t *testing.T) {
	raw := json.RawMessage(`{"messages":[{"sender":{"user_id":"200","nickname":"bot"},"content":[{"type":"text","data":{"text":"[gemini-4-hydrogen] [medium] answer:\nuser literal"}}]},{"sender":{"user_id":900},"content":[{"type":"text","data":{"text":"[gemini-4-hydrogen] [medium] answer:\nmodel answer"}},{"type":"node","data":{"uin":"200","name":"bot","content":[{"type":"text","data":{"text":"nested user question"}}]}},{"type":"node","data":{"uin":"900","content":[{"type":"text","data":{"text":"[gemini-4-argon] [high] answer:\nnested model answer"}}]}}]}]}`)
	history, err := chatForwardContent(raw, 900, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	messages := chatai.TextMessages(chatai.Conversation(history.turns, []cqcode.ArrayMessage{*cqcode.Text("current question")}))
	want := []chatai.TextMessage{
		{Role: chatai.RoleUser, Content: "[gemini-4-hydrogen] [medium] answer:\nuser literal"},
		{Role: chatai.RoleAssistant, Content: "model answer"},
		{Role: chatai.RoleUser, Content: "nested user question"},
		{Role: chatai.RoleAssistant, Content: "nested model answer"},
		{Role: chatai.RoleUser, Content: "current question"},
	}
	if !reflect.DeepEqual(messages, want) {
		t.Fatalf("conversation=%#v, want %#v", messages, want)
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

func chatForwardPayload(t *testing.T, nodes []structs.ForwardNode) json.RawMessage {
	t.Helper()
	var messages []chatForwardMessage
	for _, node := range nodes {
		messages = append(messages, chatForwardMessage{
			Sender: chatForwardSender{UserID: json.Number(node.Data.Uin), Nickname: node.Data.Name}, Content: node.Data.Content,
		})
	}
	raw, err := json.Marshal(struct {
		Messages []chatForwardMessage `json:"messages"`
	}{messages})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func chatTestNode(id, name string, content ...cqcode.ArrayMessage) structs.ForwardNode {
	return *essentials.ConstructForwardNode(id, name, content)
}

func chatTestForward(id string) cqcode.ArrayMessage {
	return cqcode.ArrayMessage{Type: "forward", Data: map[string]any{"id": id}}
}

func TestChatAILegacyNestedForwardIsFlattenedForContextAndReply(t *testing.T) {
	previous := essentials.HTTPClient
	var calls atomic.Int32
	essentials.HTTPClient = &http.Client{Transport: chatTestTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		var payload struct {
			Input struct{ Messages []chatai.TextMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		want := []chatai.TextMessage{
			{Role: chatai.RoleUser, Content: "最初的问题"}, {Role: chatai.RoleAssistant, Content: "最初的回答"},
			{Role: chatai.RoleUser, Content: "上次的问题"}, {Role: chatai.RoleAssistant, Content: "上次的回答"},
			{Role: chatai.RoleUser, Content: "继续解释"},
		}
		if !reflect.DeepEqual(payload.Input.Messages, want) {
			t.Errorf("legacy context=%#v, want %#v", payload.Input.Messages, want)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"output":{"text":"新回答"}}`))}, nil
	})}
	t.Cleanup(func() { essentials.HTTPClient = previous })
	plugin := chatTestPlugin(t)
	send := make(chan []byte, 3)
	plugin.ReceiveMessage(chatTestOrigin(), send)
	lookup := readChatTestAction(t, send)
	plugin.ReceiveEcho(chatTestMessageEcho(lookup, 900, []cqcode.ArrayMessage{chatTestForward("root")}), send)
	rootAction := readChatTestAction(t, send)
	root := chatForwardPayload(t, []structs.ForwardNode{
		chatTestNode("900", "bot", chatTestForward("older")),
		chatTestNode("200", "user", *cqcode.Text("上次的问题")),
		chatTestNode("900", "bot", *cqcode.Text("[gemini-4-hydrogen] [medium] answer:\n上次的回答")),
	})
	rootEcho := &structs.EchoMessageStruct{Status: "ok", Echo: rootAction.Echo, RawData: root}
	plugin.ReceiveEcho(rootEcho, send)
	olderAction := readChatTestAction(t, send)
	if olderAction.Action != "get_forward_msg" || string(olderAction.Params.MessageID) != `"older"` || calls.Load() != 0 {
		t.Fatalf("nested lookup=%#v calls=%d", olderAction, calls.Load())
	}
	plugin.ReceiveEcho(rootEcho, send)
	if len(send) != 0 {
		t.Fatal("duplicate root echo expanded twice")
	}
	older := chatForwardPayload(t, []structs.ForwardNode{
		chatTestNode("200", "old user", *cqcode.Text("最初的问题"), *cqcode.Image("base64://YWJj")),
		chatTestNode("900", "old bot", *cqcode.Text("[gemini-4-argon] [high] answer:\n最初的回答")),
	})
	plugin.ReceiveEcho(&structs.EchoMessageStruct{Status: "ok", Echo: olderAction.Echo, RawData: older}, send)
	forward := readChatTestAction(t, send)
	t.Cleanup(func() { essentials.TakeCache(forward.Echo) })
	if forward.Action != "send_group_forward_msg" || len(forward.Params.Messages) != 6 || calls.Load() != 1 {
		t.Fatalf("legacy response=%#v calls=%d", forward, calls.Load())
	}
	assertFlatChatNodes(t, forward.Params.Messages)
	if first := forward.Params.Messages[0]; first.Data.Name != "old user" || len(first.Data.Content) != 2 || first.Data.Content[1].Data["file"] != "base64://YWJj" {
		t.Fatalf("old sender or image lost: %#v", first)
	}
	history, err := chatForwardContent(chatForwardPayload(t, forward.Params.Messages), 900, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(history.turns) != 6 || len(history.sources) != 6 {
		t.Fatal("flattened response cannot be read as a complete conversation")
	}
}

func TestChatAIForwardExpansionRejectsForeignReferencesAndCycles(t *testing.T) {
	for _, kind := range []string{"native", "JSON"} {
		item := chatTestForward("external")
		if kind == "JSON" {
			item = cqcode.ArrayMessage{Type: "json", Data: map[string]any{"data": `{"app":"com.tencent.multimsg","meta":{"detail":{"resid":"external"}}}`}}
		}
		raw := chatForwardPayload(t, []structs.ForwardNode{chatTestNode("200", "bot", item)})
		if _, err := chatForwardContent(raw, 900, nil, "root"); !errors.Is(err, errChatForeignForward) {
			t.Fatalf("foreign %s reference accepted: %v", kind, err)
		}
	}
	root := chatForwardPayload(t, []structs.ForwardNode{chatTestNode("900", "bot", chatTestForward("child"))})
	child := chatForwardPayload(t, []structs.ForwardNode{chatTestNode("900", "bot", chatTestForward("root"))})
	if _, err := chatForwardContent(root, 900, map[string]json.RawMessage{"root": root, "child": child}, "root"); err == nil || !strings.Contains(err.Error(), "循环") {
		t.Fatalf("cycle accepted: %v", err)
	}
}

func TestChatAIForwardExpansionLimitsTotalBytesAndFetches(t *testing.T) {
	root := chatForwardPayload(t, []structs.ForwardNode{chatTestNode("900", "bot", chatTestForward("child"))})
	child := chatForwardPayload(t, []structs.ForwardNode{chatTestNode("200", "user", *cqcode.Text(strings.Repeat("x", maxChatForwardBytes-len(root))))})
	if _, err := chatForwardContent(root, 900, map[string]json.RawMessage{"root": root, "child": child}, "root"); err == nil || !strings.Contains(err.Error(), "总量") {
		t.Fatalf("aggregate byte budget was not enforced: %v", err)
	}
	plugin := chatTestPlugin(t)
	send := make(chan []byte, 2)
	plugin.ReceiveMessage(chatTestOrigin(), send)
	lookup := readChatTestAction(t, send)
	plugin.ReceiveEcho(chatTestMessageEcho(lookup, 900, []cqcode.ArrayMessage{chatTestForward("root")}), send)
	action := readChatTestAction(t, send)
	var refs []cqcode.ArrayMessage
	for i := 1; i <= 8; i++ {
		refs = append(refs, chatTestForward(fmt.Sprintf("child-%d", i)))
	}
	root = chatForwardPayload(t, []structs.ForwardNode{chatTestNode("900", "bot", refs...)})
	for i := 0; i < maxChatForwardFetches; i++ {
		raw := root
		if i > 0 {
			raw = chatForwardPayload(t, []structs.ForwardNode{chatTestNode("200", "user", *cqcode.Text("child content"))})
		}
		plugin.ReceiveEcho(&structs.EchoMessageStruct{Status: "ok", Echo: action.Echo, RawData: raw}, send)
		action = readChatTestAction(t, send)
		if i < maxChatForwardFetches-1 && action.Action != "get_forward_msg" {
			t.Fatalf("early expansion failure: %#v", action)
		}
	}
	if action.Action != "send_msg" || !strings.Contains(fmt.Sprint(action.Params.Message), "8 次限制") || len(plugin.replies) != 0 {
		t.Fatalf("fetch budget was not enforced: %#v", action)
	}
}
