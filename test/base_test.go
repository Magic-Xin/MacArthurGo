package test

import (
	"MacArthurGo/base"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfig_Valid(t *testing.T) {
	old := base.Config
	t.Cleanup(func() { base.Config = old })

	path := writeTestConfig(t, `{
		"address": "http://127.0.0.1:3001",
		"plugins": {
			"repeat": {"probability": 0.4, "commonProbability": 0.01},
			"picSearch": {"ascii2d": {"timeoutSeconds": 90}}
		}
	}`)
	if err := base.LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if base.Config.Address != "http://127.0.0.1:3001" {
		t.Fatalf("Config.Address = %q", base.Config.Address)
	}
	if base.Config.ConfigPath != path {
		t.Fatalf("Config.ConfigPath = %q, want %q", base.Config.ConfigPath, path)
	}
	if base.Config.Plugins.ChatAI.HistoryHours != 24 {
		t.Fatal("expected default conversation expiry")
	}
	if chat := base.Config.Plugins.ChatAI; chat.UserRPM != 1 || chat.GroupRPM != 3 {
		t.Fatalf("unexpected default RPM: user=%d group=%d", chat.UserRPM, chat.GroupRPM)
	}
	if grok := base.Config.Plugins.ChatAI.Grok; grok.Enable || len(grok.Args) != 1 || grok.Args[0] != "/gr" || grok.ReasoningEffort != "medium" {
		t.Fatal("unexpected Grok defaults for existing configurations")
	}
	if gemini := base.Config.Plugins.ChatAI.Gemini.ReasoningEffort; gemini.Flash != "medium" || gemini.Pro != "medium" {
		t.Fatalf("unexpected Gemini effort defaults: %+v", gemini)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted base.Configuration
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if gemini := persisted.Plugins.ChatAI.Gemini.ReasoningEffort; gemini.Flash != "medium" || gemini.Pro != "medium" {
		t.Fatalf("missing Gemini effort defaults were not written back to config: %+v", gemini)
	}
	if grok := persisted.Plugins.ChatAI.Grok.ReasoningEffort; grok != "medium" {
		t.Fatalf("missing Grok effort default was not written back to config: %q", grok)
	}
	if summary := base.Config.Plugins.GroupSummary; summary.DataDir != base.DefaultGroupSummaryDir {
		t.Fatalf("unexpected default groupSummary.dataDir: %q", summary.DataDir)
	}
	if summary := persisted.Plugins.GroupSummary; summary.DataDir != base.DefaultGroupSummaryDir {
		t.Fatalf("missing groupSummary.dataDir was not written back to config: %q", summary.DataDir)
	}
	if base.Config.StartTime == 0 {
		t.Fatal("Config.StartTime was not initialized")
	}
	if threshold := base.Config.Plugins.PicSearch.SoutuBot.SimilarityThreshold; threshold != 45 {
		t.Fatalf("SoutuBot similarity threshold = %.2f, want 45", threshold)
	}
}

func TestChatAIRPMConfig(t *testing.T) {
	previous := base.Config
	t.Cleanup(func() { base.Config = previous })
	for _, tc := range []struct {
		settings    string
		user, group int
	}{
		{`{"userRPM":2}`, 2, 3},
		{`{"groupRPM":5}`, 1, 5},
		{`{"userRPM":3,"groupRPM":10}`, 3, 10},
		{`{"userRPM":0,"groupRPM":0}`, 1, 3},
	} {
		path := writeTestConfig(t, `{"address":"http://localhost","plugins":{"chatAI":`+tc.settings+`}}`)
		if err := base.LoadConfig(path); err != nil {
			t.Fatal(err)
		}
		if err := base.Config.UpdateConfig(); err != nil {
			t.Fatal(err)
		}
		if err := base.LoadConfig(path); err != nil {
			t.Fatal(err)
		}
		if chat := base.Config.Plugins.ChatAI; chat.UserRPM != tc.user || chat.GroupRPM != tc.group {
			t.Fatalf("%s: got RPM user=%d group=%d", tc.settings, chat.UserRPM, chat.GroupRPM)
		}
	}
}

func TestLoadConfig_Invalid(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{name: "address", content: `{"address":"ws://127.0.0.1"}`, want: "http:// or https://"},
		{name: "signserver credentials", content: `{"address":"http://localhost","signserver":"https://user:pass@example.com"}`, want: "signserver.address"},
		{name: "signserver scheme", content: `{"address":"http://localhost","signserver":{"address":"file:///tmp"}}`, want: "signserver.address"},
		{name: "probability", content: `{"address":"http://127.0.0.1","plugins":{"repeat":{"probability":1.1}}}`, want: "probability"},
		{name: "soutubot timeout", content: `{"address":"http://127.0.0.1","plugins":{"picSearch":{"soutuBot":{"timeoutSeconds":-1}}}}`, want: "soutuBot.timeoutSeconds"},
		{name: "soutubot threshold", content: `{"address":"http://127.0.0.1","plugins":{"picSearch":{"soutuBot":{"similarityThreshold":101}}}}`, want: "soutuBot.similarityThreshold"},
		{name: "google timeout", content: `{"address":"http://127.0.0.1","plugins":{"picSearch":{"googleLens":{"timeoutSeconds":-1}}}}`, want: "googleLens.timeoutSeconds"},
		{name: "jm password", content: `{"address":"http://127.0.0.1","plugins":{"jm":{"enable":true}}}`, want: "jm.pdfPassword"},
		{name: "jm remote directory", content: `{"address":"http://127.0.0.1","plugins":{"jm":{"serverDataDir":"relative"}}}`, want: "serverDataDir"},
		{name: "AI history", content: `{"address":"http://127.0.0.1","plugins":{"chatAI":{"historyHours":-1}}}`, want: "historyHours"},
		{name: "AI user RPM", content: `{"address":"http://localhost","plugins":{"chatAI":{"userRPM":-1}}}`, want: "chatAI.userRPM"},
		{name: "AI group RPM", content: `{"address":"http://localhost","plugins":{"chatAI":{"groupRPM":-1}}}`, want: "chatAI.groupRPM"},
		{name: "Gemini flash effort", content: `{"address":"http://127.0.0.1","plugins":{"chatAI":{"gemini":{"reasoningEffort":{"flash":"none","pro":"medium"}}}}}`, want: "gemini.reasoningEffort.flash"},
		{name: "Gemini pro minimal effort", content: `{"address":"http://127.0.0.1","plugins":{"chatAI":{"gemini":{"reasoningEffort":{"flash":"minimal","pro":"minimal"}}}}}`, want: "gemini.reasoningEffort.pro"},
		{name: "Gemini pro effort", content: `{"address":"http://127.0.0.1","plugins":{"chatAI":{"gemini":{"reasoningEffort":{"flash":"low","pro":"none"}}}}}`, want: "gemini.reasoningEffort.pro"},
		{name: "Grok effort", content: `{"address":"http://127.0.0.1","plugins":{"chatAI":{"grok":{"reasoningEffort":"none"}}}}`, want: "grok.reasoningEffort"},
		{name: "jm workers", content: `{"address":"http://127.0.0.1","plugins":{"jm":{"chapterWorkers":-1}}}`, want: "jm.chapterWorkers"},
		{name: "trailing value", content: `{"address":"http://127.0.0.1"} {}`, want: "multiple JSON values"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			old := base.Config
			defer func() { base.Config = old }()
			err := base.LoadConfig(writeTestConfig(t, test.content))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("LoadConfig() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestSignServerConfig(t *testing.T) {
	old := base.Config
	t.Cleanup(func() { base.Config = old })
	for _, tc := range []struct{ setting, address, token string }{
		{`""`, "", ""},
		{`"http://localhost:8081"`, "http://localhost:8081", ""},
		{`{"address":"https://example.org/prefix","authToken":"sample"}`, "https://example.org/prefix", "sample"},
	} {
		path := writeTestConfig(t, `{"address":"http://localhost","signserver":`+tc.setting+`}`)
		if err := base.LoadConfig(path); err != nil {
			t.Fatal(err)
		}
		if err := base.Config.UpdateConfig(); err != nil {
			t.Fatal(err)
		}
		if err := base.LoadConfig(path); err != nil {
			t.Fatal(err)
		}
		if got := base.Config.SignServer; got.Address != tc.address || got.AuthToken != tc.token {
			t.Fatal("signserver config changed during round trip")
		}
	}
}

func TestConfiguration_UpdateConfig(t *testing.T) {
	old := base.Config
	t.Cleanup(func() { base.Config = old })

	path := writeTestConfig(t, `{"address":"http://127.0.0.1"}`)
	if err := base.LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	base.Config.BannedList = []int64{10001, 10002}
	if err := base.Config.UpdateConfig(); err != nil {
		t.Fatalf("UpdateConfig() error = %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("saved config is invalid JSON: %v", err)
	}
	if _, exists := saved["ConfigPath"]; exists {
		t.Fatal("runtime ConfigPath was serialized")
	}
	banned, ok := saved["bannedList"].([]any)
	if !ok || len(banned) != 2 {
		t.Fatalf("saved bannedList = %#v", saved["bannedList"])
	}
}

func writeTestConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBanListRollbackAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cfg := &base.Configuration{Address: "http://localhost", ConfigPath: filepath.Join(dir, "missing", "config.json")}
	if err := cfg.SetBanned(42, true); err == nil || len(cfg.BannedList) != 0 {
		t.Fatalf("ban persisted after write failure: %v", err)
	}
	cfg.ConfigPath = filepath.Join(dir, "config.json")
	if err := cfg.SetBanned(42, true); err != nil {
		t.Fatal(err)
	}
	var saved base.Configuration
	raw, err := os.ReadFile(cfg.ConfigPath)
	if err != nil || json.Unmarshal(raw, &saved) != nil || len(saved.BannedList) != 1 || saved.BannedList[0] != 42 {
		t.Fatal("ban not persisted")
	}
	if err := cfg.SetBanned(42, false); err != nil || len(cfg.BannedList) != 0 {
		t.Fatalf("unban: %v", err)
	}
}

func TestDefaultV2Configuration(t *testing.T) {
	previous := base.Config
	defer func() { base.Config = previous }()
	if err := base.LoadConfig(filepath.Join("..", "config.json.default")); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(base.Config.Address, "http://") {
		t.Fatal("unexpected V2 default endpoint")
	}
	if grok := base.Config.Plugins.ChatAI.Grok; !grok.Enable || grok.APIKey != "" || len(grok.Args) != 1 || grok.Args[0] != "/gr" || grok.ReasoningEffort != "medium" {
		t.Fatal("unexpected default Grok configuration")
	}
	if gemini := base.Config.Plugins.ChatAI.Gemini.ReasoningEffort; gemini.Flash != "medium" || gemini.Pro != "medium" {
		t.Fatalf("unexpected default Gemini reasoningEffort: %+v", gemini)
	}
	if summary := base.Config.Plugins.GroupSummary; summary.ModelArg != "/gh" || summary.DataDir != base.DefaultGroupSummaryDir {
		t.Fatalf("unexpected default groupSummary configuration: %+v", summary)
	}
	for _, rule := range base.Config.Plugins.Corpus.Rules {
		if rule.Reply == "" && len(rule.Segments) == 0 {
			t.Fatal("empty sample corpus rule")
		}
	}
}

func TestGeminiEffortConfigPersistence(t *testing.T) {
	old := base.Config
	t.Cleanup(func() { base.Config = old })

	// Partial config fills only the missing field with medium and persists it.
	partialPath := writeTestConfig(t, `{"address":"http://localhost","plugins":{"chatAI":{"gemini":{"reasoningEffort":{"flash":"minimal"}},"grok":{"reasoningEffort":"high"}}}}`)
	if err := base.LoadConfig(partialPath); err != nil {
		t.Fatal(err)
	}
	if got := base.Config.Plugins.ChatAI.Gemini.ReasoningEffort; got.Flash != "minimal" || got.Pro != "medium" {
		t.Fatalf("partial Gemini reasoningEffort = %+v", got)
	}
	raw, err := os.ReadFile(partialPath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted base.Configuration
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if got := persisted.Plugins.ChatAI.Gemini.ReasoningEffort; got.Flash != "minimal" || got.Pro != "medium" {
		t.Fatalf("persisted Gemini reasoningEffort = %+v", got)
	}
	if persisted.Plugins.GroupSummary.DataDir != base.DefaultGroupSummaryDir {
		t.Fatalf("persisted groupSummary.dataDir = %q, want %q", persisted.Plugins.GroupSummary.DataDir, base.DefaultGroupSummaryDir)
	}

	// Complete config is not rewritten on load.
	const completeContent = `{"address":"http://localhost","plugins":{"groupSummary":{"modelArg":"/gr","dataDir":"custom/summary"},"chatAI":{"gemini":{"reasoningEffort":{"flash":"low","pro":"xhigh"}},"grok":{"reasoningEffort":"high"}}}}`
	completePath := writeTestConfig(t, completeContent)
	if err := base.LoadConfig(completePath); err != nil {
		t.Fatal(err)
	}
	if got := base.Config.Plugins.ChatAI.Gemini.ReasoningEffort; got.Flash != "low" || got.Pro != "xhigh" {
		t.Fatalf("complete Gemini reasoningEffort = %+v", got)
	}
	if got := base.Config.Plugins.GroupSummary; got.ModelArg != "/gr" || got.DataDir != "custom/summary" {
		t.Fatalf("complete groupSummary = %+v", got)
	}
	after, err := os.ReadFile(completePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != completeContent {
		t.Fatalf("complete config was unexpectedly rewritten: %s", string(after))
	}
}
