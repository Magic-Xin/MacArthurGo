package plugins

import (
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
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

func chatTestPlugin(t *testing.T) *ChatAI {
	t.Helper()
	cfg := useChatTestConfig(t)
	cfg.Plugins.ChatAI.UserWhitelist = []int64{200, 201}
	return &ChatAI{
		ChatGPT: &chatai.ChatGPT{}, QWen: &chatai.QWen{Enabled: true, Args: []string{"/q"}, Model: "test"},
		Gemini: &chatai.Gemini{}, Github: &chatai.Github{}, FullArgs: []string{"/q"},
	}
}

func chatTestOrigin() *bot.Message {
	origin := &bot.Message{SelfID: 900, Scene: "group", GroupID: 100, UserID: 200, Seq: 300, Command: "/q",
		Args: []bot.Segment{bot.Reply(42), bot.Text("继续解释")}}
	origin.Sender.Nickname = "本次提问者"
	return origin
}

func TestChatAIRejectsExternalOrUnavailableForward(t *testing.T) {
	for _, tc := range []struct {
		sender int64
		seg    bot.Segment
		want   string
	}{
		{800, bot.Segment{Type: bot.ForwardKind}, "只支持"},
		{800, bot.Segment{Type: bot.AppKind, JSON: `{"app":"com.tencent.multimsg"}`}, "只支持"},
		{900, bot.Segment{Type: bot.ForwardKind}, "没有可用"},
	} {
		plugin := chatTestPlugin(t)
		api := &chatAPI{source: bot.Message{UserID: tc.sender, Seq: 42, Scene: bot.Group, GroupID: 100, Segments: []bot.Segment{tc.seg}}}
		plugin.ReceiveMessage(chatTestOrigin(), api.session(t))
		if len(api.sent) != 1 || !strings.Contains(api.last(t)[1].Text, tc.want) {
			t.Fatal(api.sent)
		}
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
	for _, kind := range []bot.Scene{bot.Group, bot.Friend} {
		t.Run(string(kind), func(t *testing.T) {
			plugin := chatTestPlugin(t)
			origin := chatTestOrigin()
			origin.Scene = kind
			if kind == bot.Friend {
				origin.GroupID = 0
			}
			api := &chatAPI{source: bot.Message{Scene: kind, GroupID: origin.GroupID, Seq: 42, UserID: 900, Segments: []bot.Segment{{Type: bot.ForwardKind}}}}
			plugin.historyTTL = time.Hour
			if err := essentials.OpenDatabase(t.TempDir() + "/cache.db"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { essentials.CloseDatabase() })
			if err := essentials.InitConversations(); err != nil {
				t.Fatal(err)
			}
			nodesToSave := []bot.Node{
				{UserID: 200, Name: "user", Segments: []bot.Segment{bot.Text("以前的问题")}},
				{UserID: 900, Name: "bot", Segments: []bot.Segment{bot.Text("[gemini-4-helium] [medium] answer:\n以前的回答")}},
			}
			if err := essentials.SaveConversation(conversationRef(origin, 42), historySnapshot(nodesToSave)); err != nil {
				t.Fatal(err)
			}
			plugin.ReceiveMessage(origin, api.session(t))
			if len(api.refs) != 1 || api.refs[0] != origin.Reference(42) || len(api.sent) != 1 || api.targets[0] != origin.Target() {
				t.Fatal(api)
			}
			nodes := api.last(t)[0].Nodes
			if len(nodes) != 4 || nodes[0].Name != "user" || nodes[1].Name != "bot" || nodes[2].Segments[0].Text != "继续解释" || timedAnswer(t, nodes[3].Segments[0].Text) != "test: 本次回答" {
				t.Fatal(nodes)
			}
			history, err := plugin.restoreConversation(origin, 43, api.session(t))
			if err != nil || history == nil || len(history.turns) != 4 {
				t.Fatalf("saved history: %#v, %v", history, err)
			}
			other := *origin
			other.UserID++
			other.GroupID++
			if data, err := plugin.restoreConversation(&other, 43, api.session(t)); err != nil || data != nil {
				t.Fatal("conversation leaked across peers")
			}
			other = *origin
			other.SelfID++
			if q, err := plugin.restoreConversation(&other, 43, api.session(t)); err != nil || q != nil {
				t.Fatal("conversation leaked across accounts")
			}
		})
	}
	if calls.Load() != 2 {
		t.Fatalf("model calls = %d, want 2", calls.Load())
	}
}

func TestHistorySnapshotSkipsUnreferencedMedia(t *testing.T) {
	node := bot.Node{UserID: 42, Name: "author", Segments: []bot.Segment{
		bot.Text("prompt"), bot.Image("base64://private"), bot.Image("https://example.com/token"), bot.Mention(999),
	}}
	snapshot := historySnapshot([]bot.Node{node})
	if string(snapshot) != `[{"Sender":42,"Name":"author","Text":"prompt"}]` {
		t.Fatal(string(snapshot))
	}
	node.Segments = []bot.Segment{bot.Text(strings.Repeat("x", maxChatForwardBytes))}
	if historySnapshot([]bot.Node{node}) != nil {
		t.Fatal("saved oversized conversation")
	}
}
