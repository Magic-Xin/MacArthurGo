package chatai

import (
	"MacArthurGo/internal/bot"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/genai"
)

func TestGeminiToolsForTextModels(t *testing.T) {
	for _, model := range []string{GeminiFlashModel, GeminiProModel} {
		tools := geminiTools(model)
		if len(tools) != 1 || tools[0].GoogleSearch == nil || tools[0].GoogleMaps != nil || tools[0].URLContext != nil {
			t.Errorf("%s tools = %#v", model, tools)
		}
	}
	if tools := geminiTools(GeminiImageModel); len(tools) != 0 {
		t.Errorf("image model tools = %#v", tools)
	}
}

func TestParseGeminiThinking(t *testing.T) {
	for _, test := range []struct {
		text, want string
		level      genai.ThinkingLevel
	}{
		{"low explain", "explain", genai.ThinkingLevelLow},
		{"high 为什么", "为什么", genai.ThinkingLevelHigh},
		{"high为什么", "high为什么", ""},
		{"mid explain", "mid explain", ""},
		{"medium explain", "explain", genai.ThinkingLevelMedium},
		{"HIGH\nexplain", "explain", genai.ThinkingLevelHigh},
		{"  high\texplain", "explain", genai.ThinkingLevelHigh},
		{"low", "", genai.ThinkingLevelLow},
		{"highway", "highway", ""},
		{"medium-sized", "medium-sized", ""},
		{"explain high", "explain high", ""},
	} {
		t.Run(test.text, func(t *testing.T) {
			message := []bot.Segment{bot.Reply(42), bot.Text(test.text), bot.Image("keep.png"), bot.Text("high later")}
			got, level := ParseGeminiThinking(message, GeminiProModel)
			if level != test.level || got[1].Text != test.want || got[0].Type != "reply" || got[2].Type != "image" || got[3].Text != "high later" {
				t.Fatalf("parsed = %#v, %q", got, level)
			}
			if message[1].Text != test.text {
				t.Fatal("parser mutated the cached original message")
			}
		})
	}
	message := []bot.Segment{bot.Text("high draw")}
	if got, level := ParseGeminiThinking(message, GeminiImageModel); level != "" || got[0].Text != "high draw" {
		t.Fatalf("image command consumed thinking argument: %#v, %q", got, level)
	}
}

func TestGeminiRequestsAndAnswerOnlyResponse(t *testing.T) {
	for _, test := range []struct {
		name, model, prompt, wantPrompt string
		level                           genai.ThinkingLevel
		quoted                          bool
	}{
		{"pro default", GeminiProModel, "explain", "explain", genai.ThinkingLevelMedium, false},
		{"pro xhigh", GeminiProModel, "XHIGH explain", "explain", genai.ThinkingLevelXhigh, true},
		{"pro literal minimal", GeminiProModel, "minimal explain", "minimal explain", genai.ThinkingLevelMedium, false},
		{"pro high", GeminiProModel, "high explain", "explain", genai.ThinkingLevelHigh, false},
		{"flash default", GeminiFlashModel, "explain", "explain", genai.ThinkingLevelMedium, false},
		{"flash minimal", GeminiFlashModel, "minimal explain", "explain", genai.ThinkingLevelMinimal, false},
		{"flash xhigh", GeminiFlashModel, "xhigh high school", "high school", genai.ThinkingLevelXhigh, false},
		{"flash low", GeminiFlashModel, "low explain", "explain", genai.ThinkingLevelLow, false},
		{"flash literal mid", GeminiFlashModel, "mid explain", "mid explain", genai.ThinkingLevelMedium, false},
		{"flash medium", GeminiFlashModel, "medium explain", "explain", genai.ThinkingLevelMedium, false},
		{"quoted literal mid", GeminiProModel, "MID explain", "MID explain", genai.ThinkingLevelMedium, true},
		{"quoted default", GeminiFlashModel, "explain", "explain", genai.ThinkingLevelMedium, true},
		{"flash high separate", GeminiFlashModel, "high 为什么", "为什么", genai.ThinkingLevelHigh, false},
		{"flash high joined", GeminiFlashModel, "high为什么", "high为什么", genai.ThinkingLevelMedium, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if !strings.HasSuffix(r.URL.Path, "/models/"+test.model+":generateContent") {
					t.Errorf("request path = %q", r.URL.Path)
				}
				var request struct {
					Contents   []*genai.Content  `json:"contents"`
					Tools      []*genai.Tool     `json:"tools"`
					ToolConfig *genai.ToolConfig `json:"toolConfig"`
					Config     struct {
						Thinking *genai.ThinkingConfig `json:"thinkingConfig"`
					} `json:"generationConfig"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode request: %v", err)
					http.Error(w, "bad JSON", http.StatusBadRequest)
					return
				}
				thinking := request.Config.Thinking
				if thinking == nil || thinking.ThinkingLevel != test.level || thinking.IncludeThoughts || thinking.ThinkingBudget != nil {
					t.Errorf("thinking config = %#v", thinking)
				}
				var texts []string
				for _, content := range request.Contents {
					for _, part := range content.Parts {
						texts = append(texts, part.Text)
					}
				}
				wantTexts := []string{test.wantPrompt}
				if test.quoted {
					wantTexts = append([]string{"quoted source"}, wantTexts...)
				}
				if !reflect.DeepEqual(texts, wantTexts) {
					t.Errorf("sent texts = %#v, want %#v", texts, wantTexts)
				}
				if len(request.Tools) != 1 || request.Tools[0].GoogleSearch == nil || request.Tools[0].GoogleMaps != nil || request.Tools[0].URLContext != nil {
					t.Errorf("tools = %#v", request.Tools)
				}
				if request.ToolConfig != nil {
					t.Errorf("unexpected tool config = %#v", request.ToolConfig)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"first ","thought":true},{"text":"thought","thought":true},{"text":"First "},{"text":"**answer**","thoughtSignature":"c2lnbmF0dXJl"}]},"groundingMetadata":{"groundingChunks":[{"web":{"title":"Search result","uri":"https://example.com/result"}}]}}]}`))
			}))
			defer server.Close()
			gemini := &Gemini{ApiKey: "test-key", httpOptions: genai.HTTPOptions{BaseURL: server.URL}}
			message := []bot.Segment{bot.Text(test.prompt)}
			var history []Turn
			if test.quoted {
				message = append([]bot.Segment{bot.Reply(42)}, message...)
				history = []Turn{{Role: RoleUser, Content: []bot.Segment{bot.Text("quoted source")}}}
			}
			responses, err := gemini.RequireConversation(t.Context(), message, history, test.model)
			if err != nil {
				t.Fatal(err)
			}
			prefix := "[" + test.model + "] [" + strings.ToLower(string(test.level)) + "]"
			want := []string{
				prefix + " answer:\nFirst answer",
			}
			if len(responses) != 1 || withoutTiming(t, responses[0]) != want[0] || calls.Load() != 1 {
				t.Fatalf("responses = %#v, want %#v; API calls = %d", responses, want, calls.Load())
			}
		})
	}
}

func TestGeminiAnswerWithoutThinkingSummary(t *testing.T) {
	resp := &genai.GenerateContentResponse{Candidates: []*genai.Candidate{nil, {Content: &genai.Content{Parts: []*genai.Part{nil, {Text: "answer"}}}}}}
	got := formatGeminiResponse(resp, GeminiProModel, genai.ThinkingLevelHigh)
	want := []string{"[gemini-4-neon] [high] answer:\nanswer"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("response = %#v, want %#v", got, want)
	}
}

func TestGeminiFailedRequestIncludesThinkingLevel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"test failure","status":"INVALID_ARGUMENT"}}`))
	}))
	defer server.Close()
	gemini := &Gemini{ApiKey: "test-key", httpOptions: genai.HTTPOptions{BaseURL: server.URL}}
	for _, test := range []struct {
		name, model, effort string
		level               genai.ThinkingLevel
	}{
		{"pro default", GeminiProModel, "medium", ""},
		{"flash default", GeminiFlashModel, "medium", ""},
		{"pro xhigh", GeminiProModel, "xhigh", genai.ThinkingLevelXhigh},
		{"flash minimal", GeminiFlashModel, "minimal", genai.ThinkingLevelMinimal},
		{"pro high", GeminiProModel, "high", genai.ThinkingLevelHigh},
		{"flash low", GeminiFlashModel, "low", genai.ThinkingLevelLow},
	} {
		t.Run(test.name, func(t *testing.T) {
			responses, err := gemini.GetResponse(t.Context(), []*genai.Part{{Text: "explain"}}, test.model, test.level)
			if err == nil || len(responses) != 1 {
				t.Fatalf("responses = %#v, error = %v", responses, err)
			}
			prefix := "[" + test.model + "] [" + test.effort + "]"
			if !strings.HasPrefix(responses[0], prefix+" answer:\nGemini generate error:") || !strings.Contains(responses[0], "test failure") {
				t.Fatalf("error response lost its model, effort, or reason: %#v", responses)
			}
		})
	}
}

func TestGeminiConfiguredDefaultEffortAndOverride(t *testing.T) {
	for _, test := range []struct {
		name, model, flashDefault, proDefault, prompt, wantPrompt string
		wantLevel                                                 genai.ThinkingLevel
	}{
		{"flash configured minimal", GeminiFlashModel, "minimal", "high", "explain", "explain", genai.ThinkingLevelMinimal},
		{"flash configured low overridden by xhigh", GeminiFlashModel, "low", "high", "xhigh explain", "explain", genai.ThinkingLevelXhigh},
		{"pro configured high", GeminiProModel, "minimal", "high", "explain", "explain", genai.ThinkingLevelHigh},
		{"pro configured xhigh overridden by low", GeminiProModel, "minimal", "xhigh", "low explain", "explain", genai.ThinkingLevelLow},
		{"pro unsupported minimal keeps configured default", GeminiProModel, "minimal", "high", "minimal explain", "minimal explain", genai.ThinkingLevelHigh},
		{"invalid configured pro minimal falls back to medium", GeminiProModel, "minimal", "minimal", "explain", "explain", genai.ThinkingLevelMedium},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Contents []*genai.Content `json:"contents"`
					Config   struct {
						Thinking *genai.ThinkingConfig `json:"thinkingConfig"`
					} `json:"generationConfig"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode request: %v", err)
					http.Error(w, "bad JSON", http.StatusBadRequest)
					return
				}
				if request.Config.Thinking == nil || request.Config.Thinking.ThinkingLevel != test.wantLevel {
					t.Errorf("thinking config = %#v, want %q", request.Config.Thinking, test.wantLevel)
				}
				if len(request.Contents) != 1 || len(request.Contents[0].Parts) != 1 || request.Contents[0].Parts[0].Text != test.wantPrompt {
					t.Errorf("sent contents = %#v, want %q", request.Contents, test.wantPrompt)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}]}`))
			}))
			defer server.Close()
			gemini := &Gemini{
				ApiKey:               "test-key",
				FlashReasoningEffort: test.flashDefault,
				ProReasoningEffort:   test.proDefault,
				httpOptions:          genai.HTTPOptions{BaseURL: server.URL},
			}
			responses, err := gemini.RequireConversation(t.Context(), []bot.Segment{bot.Text(test.prompt)}, nil, test.model)
			if err != nil {
				t.Fatal(err)
			}
			want := "[" + test.model + "] [" + strings.ToLower(string(test.wantLevel)) + "] answer:\nok"
			if len(responses) != 1 || withoutTiming(t, responses[0]) != want {
				t.Fatalf("responses = %#v, want %q", responses, want)
			}
		})
	}
}

func TestGeminiImageResponsePreservesImages(t *testing.T) {
	resp := &genai.GenerateContentResponse{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{
		{Thought: true, Text: "hidden thought"},
		{Text: "generated image"},
		{InlineData: &genai.Blob{Data: []byte("image"), MIMEType: "image/png"}},
	}}}}}
	got := formatGeminiResponse(resp, GeminiImageModel, "")
	want := []string{GeminiImageModel + " response: ", "generated image", "base64://aW1hZ2U="}
	if !reflect.DeepEqual(got, want) || geminiThinkingConfig(GeminiImageModel, "") != nil {
		t.Fatalf("image response = %#v, want %#v", got, want)
	}
}
