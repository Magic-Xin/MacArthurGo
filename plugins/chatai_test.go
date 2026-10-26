package plugins

import (
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestChatAIGeminiForwardKeepsPromptAndAnswer(t *testing.T) {
	for _, model := range []string{chatai.GeminiProModel, chatai.GeminiFlashModel} {
		t.Run(model, func(t *testing.T) {
			plugin := &ChatAI{groupForward: true}
			responses := []string{
				"[" + model + "] [medium] answer:\nanswer",
			}
			send := make(chan []byte, 1)
			origin := &structs.MessageStruct{MessageType: "group", MessageId: 88, GroupId: 123, UserId: 456, CleanMessage: []cqcode.ArrayMessage{*cqcode.Text("original prompt")}}
			origin.Sender.Nickname = "nickname"
			origin.Sender.Card = "群名片"
			plugin.sendGeminiTextResponse(origin, responses, send)
			var action struct {
				Action, Echo string
				Params       structs.GroupForward
			}
			if err := json.Unmarshal(<-send, &action); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { essentials.TakeCache(action.Echo) })
			if action.Action != "send_group_forward_msg" || !strings.HasPrefix(action.Echo, "geminiforward|88|") || action.Params.GroupId != 123 || len(action.Params.Messages) != len(responses)+1 {
				t.Fatalf("forward = %#v", action)
			}
			prompt := action.Params.Messages[0]
			if prompt.Data.Uin != "456" || prompt.Data.Name != "群名片" || len(prompt.Data.Content) != 1 || prompt.Data.Content[0].Data["text"] != "original prompt" {
				t.Fatalf("original prompt node = %#v", prompt)
			}
			for i, node := range action.Params.Messages[1:] {
				if len(node.Data.Content) != 1 || node.Data.Content[0].Type != "text" || node.Data.Content[0].Data["text"] != responses[i] {
					t.Errorf("node %d = %#v", i, node)
				}
			}
		})
	}
}

func TestChatAIGeminiPrivateAnswer(t *testing.T) {
	plugin := &ChatAI{groupForward: true}
	send := make(chan []byte, 1)
	responses := []string{"[gemini-4-argon] [medium] answer:\nanswer"}
	plugin.sendGeminiTextResponse(&structs.MessageStruct{MessageType: "private", UserId: 42}, responses, send)
	var action struct {
		Action string
		Params structs.Message
	}
	if err := json.Unmarshal(<-send, &action); err != nil {
		t.Fatal(err)
	}
	if action.Action != "send_msg" || len(action.Params.Message) != 1 || action.Params.Message[0].Data["text"] != responses[0] {
		t.Fatalf("private reply = %#v", action)
	}
}

func TestChatAIGeminiForwardFailureRepliesWithFullAnswerOnce(t *testing.T) {
	for _, test := range []struct {
		name, model, effort, status string
		retcode                     int
	}{
		{"pro failed", chatai.GeminiProModel, "high", "failed", 1200},
		{"flash failed", chatai.GeminiFlashModel, "medium", "failed", 0},
		{"nonzero retcode", chatai.GeminiProModel, "low", "ok", 1200},
	} {
		t.Run(test.name, func(t *testing.T) {
			plugin := &ChatAI{groupForward: true, panGu: true}
			origin := &structs.MessageStruct{MessageType: "group", MessageId: 88, GroupId: 123, UserId: 456,
				CleanMessage: []cqcode.ArrayMessage{*cqcode.Text("original prompt")}}
			answer := "[" + test.model + "] [" + test.effort + "] answer:\n" + strings.Repeat("中文English🙂\n", 1000)
			send := make(chan []byte, 2)
			plugin.sendGeminiTextResponse(origin, []string{answer}, send,
				&structs.MessageStruct{UserId: 789, MessageId: 42, CleanMessage: []cqcode.ArrayMessage{*cqcode.Text("quoted source")}})
			var forward struct {
				Echo   string
				Params structs.GroupForward
			}
			if err := json.Unmarshal(<-send, &forward); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { essentials.TakeCache(forward.Echo) })
			wantAnswer := forward.Params.Messages[len(forward.Params.Messages)-1].Data.Content[0].Data["text"]
			// An asynchronous acknowledgement is not a failed send.
			plugin.ReceiveEcho(&structs.EchoMessageStruct{Echo: forward.Echo, Status: "async", Retcode: 1}, send)
			if _, ok := essentials.GetCache(forward.Echo); !ok || len(send) != 0 {
				t.Fatal("asynchronous acknowledgement consumed the answer or triggered a fallback")
			}
			failure := &structs.EchoMessageStruct{Echo: forward.Echo, Status: test.status, Retcode: test.retcode, Wording: "发送转发消息失败"}
			plugin.ReceiveEcho(failure, send)
			var reply struct {
				Action, Echo string
				Params       structs.Message
			}
			select {
			case payload := <-send:
				if err := json.Unmarshal(payload, &reply); err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("missing fallback answer")
			}
			if reply.Action != "send_msg" || reply.Echo != "" || reply.Params.GroupId != origin.GroupId || len(reply.Params.Message) != 2 || reply.Params.Message[0].Type != "reply" || reply.Params.Message[0].Data["id"] != "88" || reply.Params.Message[1].Type != "text" || reply.Params.Message[1].Data["text"] != wantAnswer {
				t.Fatalf("fallback must reply once with the exact forwarded answer: %#v", reply)
			}
			if _, ok := essentials.GetCache(forward.Echo); ok {
				t.Fatal("failed forward retained its cached answer")
			}
			plugin.ReceiveEcho(failure, send)
			plugin.ReceiveEcho(&structs.EchoMessageStruct{Echo: reply.Echo, Status: "failed", Retcode: 1200}, send)
			if len(send) != 0 {
				t.Fatal("duplicate failure or failed fallback sent another reply")
			}
		})
	}
}

func TestChatAIGeminiForwardSuccessReleasesAnswer(t *testing.T) {
	plugin := &ChatAI{groupForward: true}
	send := make(chan []byte, 1)
	plugin.sendGeminiTextResponse(&structs.MessageStruct{MessageType: "group", MessageId: 88, GroupId: 123},
		[]string{"[gemini-4-argon] [medium] answer:\nanswer"}, send)
	var forward struct{ Echo string }
	if err := json.Unmarshal(<-send, &forward); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { essentials.TakeCache(forward.Echo) })
	if _, ok := essentials.GetCache(forward.Echo); !ok {
		t.Fatal("forward answer was not cached")
	}
	plugin.ReceiveEcho(&structs.EchoMessageStruct{Echo: forward.Echo, Status: "ok"}, send)
	plugin.ReceiveEcho(&structs.EchoMessageStruct{Echo: forward.Echo, Status: "failed", Retcode: 1200}, send)
	if _, ok := essentials.GetCache(forward.Echo); ok || len(send) != 0 {
		t.Fatal("successful forward retained its answer or triggered a fallback")
	}
}

func TestChatAIGeminiForwardFailuresStayWithTheirRequest(t *testing.T) {
	plugin := &ChatAI{groupForward: true}
	send := make(chan []byte, 2)
	var echoes []string
	for _, groupID := range []int64{123, 456} {
		plugin.sendGeminiTextResponse(&structs.MessageStruct{MessageType: "group", MessageId: 88, GroupId: groupID},
			[]string{"[gemini-4-argon] [medium] answer:\n" + strconv.FormatInt(groupID, 10)}, send)
		var forward struct{ Echo string }
		if err := json.Unmarshal(<-send, &forward); err != nil {
			t.Fatal(err)
		}
		echoes = append(echoes, forward.Echo)
		t.Cleanup(func() { essentials.TakeCache(forward.Echo) })
	}
	if echoes[0] == echoes[1] {
		t.Fatal("requests with the same message ID shared an echo")
	}
	for i := len(echoes) - 1; i >= 0; i-- {
		plugin.ReceiveEcho(&structs.EchoMessageStruct{Echo: echoes[i], Status: "failed", Retcode: 1200}, send)
		var reply struct{ Params structs.Message }
		if err := json.Unmarshal(<-send, &reply); err != nil {
			t.Fatal(err)
		}
		wantGroup := []int64{123, 456}[i]
		if reply.Params.GroupId != wantGroup || reply.Params.Message[1].Data["text"] != "[gemini-4-argon] [medium] answer:\n"+strconv.FormatInt(wantGroup, 10) {
			t.Fatalf("fallback was matched to the wrong request: %#v", reply)
		}
	}
}

func TestChatAIGeminiForwardKeepsQuotedSource(t *testing.T) {
	var sourceEcho structs.EchoMessageStruct
	if err := json.Unmarshal([]byte(`{"status":"ok","data":{"sender":{"user_id":42,"nickname":"quoted nickname","card":"引用者群名片"},"message":[{"type":"text","data":{"text":"quoted source"}}]}}`), &sourceEcho); err != nil {
		t.Fatal(err)
	}
	origin := &structs.MessageStruct{MessageType: "group", MessageId: 99, GroupId: 123, UserId: 456,
		CleanMessage: []cqcode.ArrayMessage{*cqcode.Reply("42"), *cqcode.Text(""), *cqcode.Text("high original prompt")}}
	origin.Sender.Nickname = "request nickname"
	plugin := &ChatAI{groupForward: true}
	send := make(chan []byte, 1)
	plugin.sendGeminiTextResponse(origin, []string{"[gemini-4-argon] [high] answer:\nanswer"}, send, geminiQuotedSource(&sourceEcho))
	var action struct {
		Echo   string
		Params structs.GroupForward
	}
	if err := json.Unmarshal(<-send, &action); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { essentials.TakeCache(action.Echo) })
	if len(action.Params.Messages) != 3 {
		t.Fatalf("quoted forward nodes = %#v", action.Params.Messages)
	}
	quoted, prompt := action.Params.Messages[0], action.Params.Messages[1]
	if quoted.Data.Uin != "42" || quoted.Data.Name != "引用者群名片" || quoted.Data.Content[0].Data["text"] != "quoted source" {
		t.Errorf("quoted source = %#v", quoted)
	}
	if prompt.Data.Uin != "456" || prompt.Data.Name != "request nickname" || len(prompt.Data.Content) != 1 || prompt.Data.Content[0].Data["text"] != "high original prompt" {
		t.Errorf("request source = %#v", prompt)
	}
	if len(origin.CleanMessage) != 3 || origin.CleanMessage[0].Type != "reply" {
		t.Fatal("forward preparation mutated the original message")
	}
}

func TestChatAIGeminiForwardSourceImageDoesNotMutateOriginal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("image"))
	}))
	defer server.Close()
	original := []cqcode.ArrayMessage{{Type: "image", Data: map[string]any{"file": "original.jpg", "url": server.URL}}}
	prepared := geminiForwardSourceContent(original)
	if len(prepared) != 1 || prepared[0].Data["file"] != "base64://aW1hZ2U=" || original[0].Data["file"] != "original.jpg" {
		t.Fatalf("prepared = %#v, original = %#v", prepared, original)
	}
}

func TestChatAIGeminiCommandModels(t *testing.T) {
	plugin := &ChatAI{
		ChatGPT: &chatai.ChatGPT{}, QWen: &chatai.QWen{}, Github: &chatai.Github{},
		Gemini:   &chatai.Gemini{Enabled: true, ArgsMap: map[string]string{"pro": "/gp", "flash": "/gf"}},
		FullArgs: []string{"/gp", "/gf"},
	}
	for _, test := range []struct{ command, model string }{{"/gp", chatai.GeminiProModel}, {"/gf", chatai.GeminiFlashModel}} {
		t.Run(test.command, func(t *testing.T) {
			send := make(chan []byte, 1)
			message := &structs.MessageStruct{MessageType: "group", MessageId: 987654321, Command: test.command,
				CleanMessage: []cqcode.ArrayMessage{*cqcode.Reply("42"), *cqcode.Text("high explain")}}
			plugin.ReceiveMessage(message, send)
			var action struct{ Action, Echo string }
			if err := json.Unmarshal(<-send, &action); err != nil || action.Action != "get_msg" || action.Echo != "gemini|987654321|"+test.model {
				t.Fatalf("command action = %#v, err = %v", action, err)
			}
		})
	}
}
