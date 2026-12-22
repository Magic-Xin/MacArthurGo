package plugins

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
)

func grokTestPlugin(t *testing.T, transport chatTestTransport) *ChatAI {
	t.Helper()
	plugin := chatTestPlugin(t)
	plugin.Grok = chatai.Grok{Enabled: true, Args: []string{"/gr"}, APIKey: "test-key", ReasoningEffort: "high"}
	plugin.FullArgs = []string{"/gr", "/aihelp"}
	previous := essentials.HTTPClient
	essentials.HTTPClient = &http.Client{Transport: transport}
	t.Cleanup(func() { essentials.HTTPClient = previous })
	return plugin
}

func grokTestResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

const grokAnswer = `{"status":"completed","output":[{"type":"reasoning","content":[{"type":"output_text","text":"private"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"**hello**"},{"type":"output_text","text":" world"}]}]}`

func TestGrokCommands(t *testing.T) {
	for _, tc := range []struct{ cmd, effort, prompt string }{
		{"/gr explain", "high", "explain"},
		{"/gr low explain", "low", "explain"},
		{"/gr medium explain", "medium", "explain"},
		{"/gr high explain", "high", "explain"},
		{"/gr XHIGH explain", "xhigh", "explain"},
		{"/gr low延迟", "high", "low延迟"},
		{"/gr mid question", "high", "mid question"},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			calls := 0
			plugin := grokTestPlugin(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != "https://api.grok.com/v1/responses" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("Content-Type") != "application/json" {
					t.Fatal("unexpected Grok request")
				}
				var req struct {
					Model     string
					Reasoning struct{ Effort string }
					Input     []chatai.TextMessage
					Store     *bool
					Tools     []struct{ Type string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Fatal(err)
				}
				if req.Model != "grok-4.7-latest" || req.Reasoning.Effort != tc.effort || len(req.Input) != 1 || req.Input[0].Role != "user" || req.Input[0].Content != tc.prompt || req.Store == nil || *req.Store {
					t.Fatalf("payload = %+v", req)
				}
				var got []string
				for _, tool := range req.Tools {
					got = append(got, tool.Type)
				}
				slices.Sort(got)
				if !slices.Equal(got, []string{"code_interpreter", "image_generation", "web_search", "x_search"}) {
					t.Fatalf("unexpected Grok tools: %v", got)
				}
				return grokTestResponse(200, grokAnswer), nil
			})
			api := &chatAPI{}
			m := &bot.Message{Scene: bot.Friend, UserID: 200, Seq: 42, Segments: []bot.Segment{bot.Text(tc.cmd)}}
			m.Parse()
			plugin.ReceiveMessage(m, api.session(t))
			parts := api.last(t)
			if calls != 1 || len(parts) != 1 || parts[0].Text != "[grok-4.7-latest] ["+tc.effort+"] answer:\nhello world" || m.Segments[0].Text != tc.cmd || m.Args[0].Text != strings.TrimPrefix(tc.cmd, "/gr ") {
				t.Fatalf("reply = %+v, input = %+v", parts, m)
			}
		})
	}
}

const grokTestPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a6l0AAAAASUVORK5CYII="

func TestGrokToolResults(t *testing.T) {
	const image = `{"type":"image_generation_call","status":"completed","result":"` + grokTestPNG + `"}`
	const tools = `{"type":"web_search_call","status":"completed"},
		{"type":"x_search_call","status":"completed"},
		{"type":"code_interpreter_call","status":"completed","result":{"text":"private"}}`
	const answer = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"result"}]}`
	t.Run("image only in private chat", func(t *testing.T) {
		plugin := grokTestPlugin(t, func(r *http.Request) (*http.Response, error) {
			return grokTestResponse(200, `{"status":"completed","output":[`+image+`]}`), nil
		})
		api := &chatAPI{}
		m := &bot.Message{Scene: bot.Friend, UserID: 200, Segments: []bot.Segment{bot.Text("/gr draw")}}
		m.Parse()
		plugin.ReceiveMessage(m, api.session(t))
		parts := api.last(t)
		if len(parts) != 1 || parts[0].Type != bot.ImageKind || parts[0].URI != "base64://"+grokTestPNG {
			t.Fatalf("unexpected image response: %+v", parts)
		}
	})
	t.Run("text and images in group forward", func(t *testing.T) {
		plugin := grokTestPlugin(t, func(r *http.Request) (*http.Response, error) {
			return grokTestResponse(200, `{"status":"completed","output":[`+strings.Join([]string{tools, image, answer, image}, ",")+`]}`), nil
		})
		plugin.groupForward = true
		api := &chatAPI{}
		m := chatTestOrigin()
		m.Segments = []bot.Segment{bot.Text("/gr search, calculate and draw")}
		m.Parse()
		plugin.ReceiveMessage(m, api.session(t))
		nodes := api.last(t)[0].Nodes
		if len(nodes) != 4 || nodes[1].Segments[0].Text != "[grok-4.7-latest] [high] answer:\nresult" {
			t.Fatalf("unexpected forward: %+v", nodes)
		}
		for _, node := range nodes[2:] {
			if part := node.Segments[0]; part.Type != bot.ImageKind || part.URI != "base64://"+grokTestPNG {
				t.Fatalf("unexpected generated image: %+v", part)
			}
		}
		if saved := string(historySnapshot(nodes)); !strings.Contains(saved, "result") || strings.Contains(saved, grokTestPNG) {
			t.Fatalf("unexpected history: %s", saved)
		}
	})
}

func TestGrokImageFollowup(t *testing.T) {
	const png = grokTestPNG
	image, err := base64.StdEncoding.DecodeString(png)
	if err != nil {
		t.Fatal(err)
	}
	if err := essentials.OpenDatabase(t.TempDir() + "/cache.db"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { essentials.CloseDatabase() })
	if err := essentials.InitConversations(); err != nil {
		t.Fatal(err)
	}
	var calls, images int
	plugin := grokTestPlugin(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "image.example" {
			images++
			if r.Header.Get("Authorization") != "" {
				t.Fatal("sent API key with image request")
			}
			return grokTestResponse(200, string(image)), nil
		}
		calls++
		var req struct {
			Input []struct {
				Role    string
				Content json.RawMessage
			}
			Reasoning struct{ Effort string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if len(req.Input) != 2*calls-1 || req.Input[0].Role != "user" {
			t.Fatalf("wrong turn count or role: %+v", req)
		}
		var parts []struct {
			Type, Text string
			URL        string `json:"image_url"`
		}
		if err := json.Unmarshal(req.Input[0].Content, &parts); err != nil || len(parts) != 2 || parts[0].Type != "input_text" || parts[0].Text != "question" || parts[1].Type != "input_image" || parts[1].URL != "data:image/png;base64,"+png {
			t.Fatalf("wrong image turn: %+v %v", parts, err)
		}
		if calls == 1 && req.Reasoning.Effort != "low" {
			t.Fatal("first turn lost low effort")
		}
		if calls == 2 && (req.Reasoning.Effort != "high" || req.Input[1].Role != "assistant" || string(req.Input[1].Content) != `"hello world"` || req.Input[2].Role != "user" || string(req.Input[2].Content) != `"followup"`) {
			t.Fatalf("wrong history: %+v", req)
		}
		return grokTestResponse(200, grokAnswer), nil
	})
	plugin.groupForward = true
	plugin.historyTTL = time.Hour
	api := &grokHistoryAPI{}
	session := bot.Session{Ctx: t.Context(), API: api}
	first := &bot.Message{SelfID: 900, Scene: bot.Group, GroupID: 100, UserID: 200, Seq: 42, Segments: []bot.Segment{bot.Text("/gr low question"), bot.Image("https://image.example/first")}}
	first.Parse()
	plugin.ReceiveMessage(first, session)
	if got := api.last(t)[0].Nodes[0].Segments[0].Text; got != "question" {
		t.Fatalf("unexpected Grok forward prompt %q", got)
	}
	second := &bot.Message{SelfID: 900, Scene: bot.Group, GroupID: 100, UserID: 201, Seq: 44, Segments: []bot.Segment{bot.Reply(43), bot.Text("/gr followup")}}
	second.Parse()
	plugin.ReceiveMessage(second, session)
	nodes := api.last(t)[0].Nodes
	if calls != 2 || images != 2 || len(nodes) != 4 || nodes[0].Segments[0].Text != "question" || nodes[0].Segments[1].URI != "https://image.example/again" || nodes[3].Segments[0].Text != "[grok-4.7-latest] [high] answer:\nhello world" {
		t.Fatalf("requests=%d, images=%d, nodes=%+v", calls, images, nodes)
	}
}

type grokHistoryAPI struct{ chatAPI }

func (a *grokHistoryAPI) GetMessage(_ context.Context, ref bot.Ref) (bot.Message, error) {
	m := bot.Message{Scene: ref.Scene, GroupID: ref.Peer, Seq: ref.Seq, UserID: 900, Segments: []bot.Segment{{Type: bot.ForwardKind}}}
	if ref.Seq == 42 {
		m.UserID = 200
		m.Segments = []bot.Segment{bot.Image("https://image.example/again")}
	}
	return m, nil
}

func TestGrokFailureAndEmptyPrompt(t *testing.T) {
	for _, tc := range []struct {
		cmd    string
		status int
		body   string
		calls  int
	}{
		{"/gr xhigh", 0, "", 0},
		{"/gr question", 401, "private API failure", 1},
		{"/gr question", 200, `{"output":[{"type":"reasoning","text":"private"}]}`, 1},
		{"/gr draw", 200, `{"output":[{"type":"image_generation_call","status":"failed","result":"YWJj"}]}`, 1},
		{"/gr draw", 200, `{"output":[{"type":"image_generation_call","status":"completed","result":"invalid!"}]}`, 1},
	} {
		calls := 0
		plugin := grokTestPlugin(t, func(r *http.Request) (*http.Response, error) {
			calls++
			return grokTestResponse(tc.status, tc.body), nil
		})
		plugin.groupForward = true
		api := &chatAPI{}
		m := chatTestOrigin()
		m.Segments = []bot.Segment{bot.Text(tc.cmd)}
		m.Parse()
		plugin.ReceiveMessage(m, api.session(t))
		parts := api.last(t)
		if calls != tc.calls || len(parts) != 2 || parts[0].Type != bot.ReplyKind || strings.Contains(parts[1].Text, "private") {
			t.Fatalf("got %+v calls=%d", parts, calls)
		}
	}
}

func TestGrokRegistrationAndHelp(t *testing.T) {
	previous := base.Config
	t.Cleanup(func() { base.Config = previous })
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"address":"http://localhost","admin":200,"plugins":{"chatAI":{"enable":true,"historyHours":0,"gemini":{"enable":true,"argsMap":{"flash":"/gf"}},"grok":{"enable":true,"apiKey":"example"}}}}`
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if err := base.LoadConfig(path); err != nil {
		t.Fatal(err)
	}
	check := func(cmd, level string) {
		t.Helper()
		plugin, err := newChatAIPlugin()
		if err != nil {
			t.Fatal(err)
		}
		api := &chatAPI{}
		m := &bot.Message{Scene: bot.Friend, UserID: 200, Segments: []bot.Segment{bot.Text("/aihelp")}}
		m.Parse()
		plugin.HandleMessage(m, api.session(t))
		help := api.last(t)[0].Text
		if !strings.Contains(help, "gemini-4-helium: /gf") {
			t.Fatal(help)
		}
		if cmd == "" {
			if strings.Contains(help, "grok-") || slices.Contains(plugin.Args, "/gr") {
				t.Fatal("Grok enabled without key or when disabled")
			}
			return
		}
		if !slices.Contains(plugin.Args, cmd) || !strings.Contains(help, "grok-4.7-latest: "+cmd) || !strings.Contains(help, "默认 "+level) || !strings.Contains(help, "xhigh") {
			t.Fatal(help)
		}
	}
	check("/gr", "high")
	g := &base.Config.Plugins.ChatAI.Grok
	g.Args = []string{"/custom"}
	g.ReasoningEffort = "medium"
	check("/custom", "medium")
	g.Args = []string{"/gr"}
	g.Enable = false
	check("", "")
	g.Enable = true
	g.APIKey = ""
	check("", "")
}
