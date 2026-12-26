package chatai

import (
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/genai"
)

func withoutTiming(t *testing.T, text string) string {
	t.Helper()
	if !timingHeading.MatchString(text) {
		t.Fatalf("missing API time: %q", text)
	}
	return timingHeading.ReplaceAllString(text, "")
}

func TestConversationCleansOnlyAssistantHeadings(t *testing.T) {
	const heading = "[gemini-4-helium] [medium] answer:\n"
	for _, test := range []struct {
		name, text, want string
		role             Role
	}{
		{"timed Gemini", "(已深度思考 12.3 秒)\n" + heading + "正文", "正文", RoleAssistant},
		{"timed Grok", "(已深度思考 0.0 秒)\r\n[grok-4.7-latest] [medium] answer:\n正文", "正文", RoleAssistant},
		{"timed Qwen", "(已深度思考 10.2 秒)\nqwen-plus: 正文", "正文", RoleAssistant},
		{"timed GitHub", "(已深度思考 1.0 秒)\ngpt-4o response:", "", RoleAssistant},
		{"user timing", "(已深度思考 1.2 秒)\n" + heading + "正文", "(已深度思考 1.2 秒)\n" + heading + "正文", RoleUser},
		{"timing in body", heading + "举例\n(已深度思考 1.2 秒)\n正文", "举例\n(已深度思考 1.2 秒)\n正文", RoleAssistant},
		{"assistant heading", heading + "正文", "正文", RoleAssistant},
		{"Grok heading", "[grok-4.7-latest] [xhigh] answer:\n正文", "正文", RoleAssistant},
		{"user literal heading", heading + "这是我的问题", heading + "这是我的问题", RoleUser},
		{"heading in body", "这是示例：\n" + heading + "示例", "这是示例：\n" + heading + "示例", RoleAssistant},
		{"preserve model example after heading", heading + "gpt-4o: example", "gpt-4o: example", RoleAssistant},
		{"legacy Gemini", "gemini-3-pro-image-preview response: 正文", "正文", RoleAssistant},
		{"legacy Qwen", "qwen-plus: 正文", "正文", RoleAssistant},
		{"legacy Github", "DeepSeek-R1 response:", "", RoleAssistant},
		{"ordinary answer label", "answer: 正文", "answer: 正文", RoleAssistant},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := []bot.Segment{bot.Text(test.text)}
			turn := PrepareTurn(Turn{Role: test.role, Content: original})
			messages := TextMessages([]Turn{turn})
			if test.want == "" {
				if len(messages) != 0 {
					t.Fatalf("metadata-only turn survived: %#v", messages)
				}
			} else if len(messages) != 1 || messages[0].Content != test.want || messages[0].Role != test.role {
				t.Fatalf("cleaned = %#v, want role %s text %q", messages, test.role, test.want)
			}
			if original[0].Text != test.text {
				t.Fatal("cleaning mutated the original forwarded card")
			}
		})
	}
}

type conversationTransport func(*http.Request) (*http.Response, error)

func (f conversationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTextProvidersSerializeConversationRoles(t *testing.T) {
	previous := essentials.HTTPClient
	t.Cleanup(func() { essentials.HTTPClient = previous })
	turns := Conversation([]Turn{
		{Role: RoleUser, Content: []bot.Segment{bot.Text("previous question")}},
		{Role: RoleAssistant, Content: []bot.Segment{bot.Text("(已深度思考 12.3 秒)\n[gemini-4-helium] [medium] answer:\nprevious answer")}},
	}, []bot.Segment{bot.Reply(42), bot.Text("current question")})
	want := []TextMessage{{RoleUser, "previous question"}, {RoleAssistant, "previous answer"}, {RoleUser, "current question"}}
	for _, provider := range []string{"ChatGPT", "Qwen", "Github"} {
		t.Run(provider, func(t *testing.T) {
			calls := 0
			essentials.HTTPClient = &http.Client{Transport: conversationTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				var request struct {
					Messages []TextMessage
					Input    struct{ Messages []TextMessage }
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				messages := request.Messages
				if provider == "Qwen" {
					messages = request.Input.Messages
				}
				if !reflect.DeepEqual(messages, want) {
					t.Errorf("wire messages = %#v, want %#v", messages, want)
				}
				body := `{"choices":[{"message":{"role":"assistant","content":"reply"}}]}`
				if provider == "Qwen" {
					body = `{"output":{"text":"reply"}}`
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			messages := TextMessages(turns)
			var responses []string
			switch provider {
			case "ChatGPT":
				responses = (&ChatGPT{ApiKey: "test", Model: "gpt-4o"}).RequireConversation(t.Context(), messages)
			case "Qwen":
				responses = (&QWen{Model: "qwen-plus"}).RequireConversation(t.Context(), messages)
			case "Github":
				responses = (&Github{}).RequireConversation(t.Context(), messages, "gpt-4o")
			}
			if calls != 1 || len(responses) == 0 || !timingHeading.MatchString(responses[0]) {
				t.Fatalf("calls=%d responses=%#v", calls, responses)
			}
		})
	}
}

func TestGeminiSerializesUserModelUserConversation(t *testing.T) {
	pngData, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a6l0AAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/image" {
			_, _ = w.Write(pngData)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/models/gemini-4-helium:generateContent") {
			t.Errorf("unexpected Gemini request path: %s", r.URL.Path)
		}
		var request struct {
			Contents         []*genai.Content
			GenerationConfig struct{ ThinkingConfig *genai.ThinkingConfig }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if len(request.Contents) != 3 {
			t.Errorf("contents = %#v", request.Contents)
		} else {
			for i, role := range []string{"user", "model", "user"} {
				content := request.Contents[i]
				partCount := 1
				if i == 1 {
					partCount = 2
				}
				if content.Role != role || len(content.Parts) != partCount || content.Parts[0].Text != []string{"high previous question", "previous answer", "current question"}[i] {
					t.Errorf("turn %d = %#v", i, content)
				}
				if i == 1 && len(content.Parts) == 2 {
					image := content.Parts[1].InlineData
					if image == nil || image.MIMEType != "image/png" || !reflect.DeepEqual(image.Data, pngData) {
						t.Errorf("model image=%#v", image)
					}
				}
			}
		}
		if config := request.GenerationConfig.ThinkingConfig; config == nil || config.ThinkingLevel != genai.ThinkingLevelLow {
			t.Errorf("thinking=%#v", config)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"reply"}]}}]}`))
	}))
	defer server.Close()
	g := &Gemini{ApiKey: "test", httpOptions: genai.HTTPOptions{BaseURL: server.URL}}
	history := []Turn{
		{Role: RoleUser, Content: []bot.Segment{bot.Text("high previous question")}},
		{Role: RoleAssistant, Content: []bot.Segment{bot.Text("(已深度思考 12.3 秒)\n[gemini-4-helium] [medium] answer:\nprevious answer")}},
	}
	history[1].Content = append(history[1].Content, bot.Image(server.URL+"/image"))
	responses, err := g.RequireConversation(t.Context(), []bot.Segment{bot.Reply(42), bot.Text("low current question")}, history, GeminiFlashModel)
	if err != nil {
		t.Fatal(err)
	}
	if len(responses) != 1 || withoutTiming(t, responses[0]) != "[gemini-4-helium] [low] answer:\nreply" {
		t.Fatalf("response=%#v", responses)
	}
}
