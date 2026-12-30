package plugins

import (
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/chatai"
	"context"
	"errors"
	"strings"
	"testing"
)

type chatAPI struct {
	bot.API
	reactions []bot.Ref
	refs      []bot.Ref
	source    bot.Message
	sent      [][]bot.Segment
	targets   []bot.Target
	failure   error
}

func (api *chatAPI) React(ctx context.Context, group, seq int64, emoji rune) error {
	if emoji != '👀' {
		panic("wrong reaction")
	}
	api.reactions = append(api.reactions, bot.Ref{Scene: bot.Group, Peer: group, Seq: seq})
	return api.failure
}
func (api *chatAPI) session(t *testing.T) bot.Session { return bot.Session{Ctx: t.Context(), API: api} }
func (api *chatAPI) GetMessage(_ context.Context, ref bot.Ref) (bot.Message, error) {
	api.refs = append(api.refs, ref)
	if api.source.Seq == 0 {
		return bot.Message{}, errors.New("missing message")
	}
	return api.source, nil
}
func (api *chatAPI) Send(_ context.Context, target bot.Target, parts []bot.Segment) (bot.Receipt, error) {
	api.sent = append(api.sent, parts)
	api.targets = append(api.targets, target)
	if parts[0].Type == bot.ForwardKind && api.failure != nil {
		return bot.Receipt{}, api.failure
	}
	return bot.Receipt{Seq: 43}, nil
}
func (api *chatAPI) last(t *testing.T) []bot.Segment {
	t.Helper()
	if len(api.sent) == 0 {
		t.Fatal("expected message")
	}
	return api.sent[len(api.sent)-1]
}
func TestChatAIGeminiForwardKeepsQuotedSource(t *testing.T) {
	plugin := &ChatAI{groupForward: true}
	api := &chatAPI{}
	origin := chatTestOrigin()
	origin.Args = append(origin.Args, bot.Image("https://example.org/a.jpg"))
	source := &bot.Message{UserID: 42, Sender: bot.Contact{Card: "quoted"}, Args: []bot.Segment{bot.Text("first")}}
	plugin.sendChatResponse(origin, []string{"answer"}, api.session(t), source)
	nodes := api.last(t)[0].Nodes
	if len(nodes) != 3 || nodes[0].Name != "quoted" || nodes[0].UserID != 42 || nodes[1].UserID != 200 || nodes[1].Segments[0].Text != "继续解释" || nodes[1].Segments[1].URI == "" || nodes[2].UserID != 900 || nodes[2].Segments[0].Text != "answer" {
		t.Fatal(nodes)
	}
	nodes[1].Segments[1].URI = "changed"
	if origin.Args[2].URI == "changed" || origin.Args[0].Type != bot.ReplyKind {
		t.Fatal("source mutated")
	}
}

func TestChatAIPrivateAnswer(t *testing.T) {
	plugin := &ChatAI{groupForward: true}
	api := &chatAPI{}
	origin := chatTestOrigin()
	origin.Scene, origin.GroupID = bot.Friend, 0
	plugin.sendChatResponse(origin, []string{"answer"}, api.session(t))
	if api.targets[0].UserID != 200 || api.last(t)[0].Text != "answer" {
		t.Fatal(api.sent)
	}
}

func TestChatAIForwardFallback(t *testing.T) {
	plugin := &ChatAI{groupForward: true}
	for _, tc := range []struct {
		name  string
		err   error
		image bool
		count int
	}{
		{"success", nil, false, 1},
		{"lost response", context.DeadlineExceeded, false, 1},
		{"explicit rejection", &bot.Rejection{Code: 500}, false, 2},
		{"with image", &bot.Rejection{Code: 500}, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &chatAPI{failure: tc.err}
			texts := []string{"[model] [high] answer:\n" + strings.Repeat("正文", 500), "end"}
			if tc.image {
				texts = append(texts, "base64://YWJj")
			}
			plugin.sendChatResponse(chatTestOrigin(), texts, api.session(t))
			if len(api.sent) != tc.count {
				t.Fatal(len(api.sent))
			}
			if tc.count == 1 {
				return
			}
			parts := api.last(t)
			if parts[0].Seq != 300 || api.targets[1].GroupID != 100 {
				t.Fatal(parts)
			}
			if tc.image {
				if parts[3].URI != "base64://YWJj" {
					t.Fatal(parts)
				}
			} else if len(parts) != 2 || parts[1].Text != strings.Join(texts, "\n\n") {
				t.Fatal("truncated fallback")
			}
		})
	}
}
func TestChatAIGeminiEffortHelp(t *testing.T) {
	c := chatTestPlugin(t)
	c.Gemini = &chatai.Gemini{Enabled: true, ArgsMap: map[string]string{"flash": "/gh", "pro": "/gn", "image": "/gi"}}
	help := c.chatHelp(chatTestOrigin())
	const wantDefault = "gemini-4-helium: /gh 可选 minimal、low、medium(默认)、high、xhigh\ngemini-4-neon: /gn 可选 low、medium(默认)、high、xhigh\n"
	if !strings.Contains(help, wantDefault) || strings.Contains(help, "mid") {
		t.Fatalf("unexpected Gemini help: %s", help)
	}

	c.Gemini.FlashReasoningEffort = "minimal"
	c.Gemini.ProReasoningEffort = "high"
	help = c.chatHelp(chatTestOrigin())
	const wantCustom = "gemini-4-helium: /gh 可选 minimal(默认)、low、medium、high、xhigh\ngemini-4-neon: /gn 可选 low、medium、high(默认)、xhigh\n"
	if !strings.Contains(help, wantCustom) {
		t.Fatalf("unexpected custom Gemini help: %s", help)
	}
}

func TestChatAIGeminiEffortConfigWiring(t *testing.T) {
	cfg := useChatTestConfig(t)
	cfg.Plugins.ChatAI.Enable = true
	cfg.Plugins.ChatAI.Gemini.Enable = true
	cfg.Plugins.ChatAI.Gemini.ArgsMap = map[string]string{"flash": "/gh", "pro": "/gn", "image": "/gi"}
	cfg.Plugins.ChatAI.Gemini.ReasoningEffort.Flash = "low"
	cfg.Plugins.ChatAI.Gemini.ReasoningEffort.Pro = "xhigh"

	registered, err := newChatAIPlugin()
	if err != nil {
		t.Fatal(err)
	}
	c := registered.Handler.(*ChatAI)
	if c.Gemini.FlashReasoningEffort != "low" || c.Gemini.ProReasoningEffort != "xhigh" {
		t.Fatalf("wired Gemini effort = flash:%q pro:%q", c.Gemini.FlashReasoningEffort, c.Gemini.ProReasoningEffort)
	}
}

func TestChatAIGeminiCommandLookup(t *testing.T) {
	for _, cmd := range []string{"/gn", "/gh"} {
		plugin := chatTestPlugin(t)
		plugin.Gemini = &chatai.Gemini{Enabled: true, ArgsMap: map[string]string{"pro": "/gn", "flash": "/gh"}}
		plugin.FullArgs = []string{"/gn", "/gh"}
		m := chatTestOrigin()
		m.Command = cmd
		api := &chatAPI{}
		plugin.ReceiveMessage(m, api.session(t))
		if len(api.refs) != 1 || api.refs[0] != m.Reference(42) {
			t.Fatal(api.refs)
		}
	}
}

func TestChatAIReactsOnlyToAcceptedGroupQuestions(t *testing.T) {
	c := chatTestPlugin(t)
	c.FullArgs = append(c.FullArgs, "/aihelp", "/ai帮助")
	api := &chatAPI{}
	m := chatTestOrigin()
	c.ReceiveMessage(m, api.session(t))
	c.ReceiveMessage(m, api.session(t)) // over quota
	m.UserID = 777
	c.ReceiveMessage(m, api.session(t)) // no permission
	m.UserID = 201
	m.Command = "/aihelp"
	c.ReceiveMessage(m, api.session(t))
	m.Command = "/chatai"
	c.ReceiveMessage(m, api.session(t))
	m.UserID = 1
	m.Scene = bot.Friend
	m.GroupID = 0
	m.Command = "/q"
	c.ReceiveMessage(m, api.session(t))
	if len(api.reactions) != 1 || api.reactions[0].Peer != 100 || api.reactions[0].Seq != 300 {
		t.Fatal(api.reactions)
	}
}
