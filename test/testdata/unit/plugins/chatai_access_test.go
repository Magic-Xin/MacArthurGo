package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func useChatTestConfig(t *testing.T) *base.Configuration {
	t.Helper()
	previous := base.Config
	cfg := &base.Configuration{Admin: 1, Address: "http://localhost:3001", ConfigPath: filepath.Join(t.TempDir(), "config.json")}
	cfg.Plugins.ChatAI.GroupWhitelist = []int64{}
	cfg.Plugins.ChatAI.UserWhitelist = []int64{}
	base.Config = cfg
	t.Cleanup(func() { base.Config = previous })
	return cfg
}

func TestChatAIWhitelistAndAdminCommands(t *testing.T) {
	cfg := useChatTestConfig(t)
	plugin := &ChatAI{FullArgs: []string{"/q"}}
	api := &chatAPI{}
	request := func(userID, groupID int64, segments ...bot.Segment) {
		kind := bot.Friend
		if groupID != 0 {
			kind = "group"
		}
		m := &bot.Message{Scene: kind, UserID: userID, GroupID: groupID, Seq: 1, Segments: segments}
		m.Parse()
		plugin.ReceiveMessage(m, api.session(t))
	}
	question := []bot.Segment{bot.Reply(42), bot.Text("/q 继续")}
	request(200, 100, question...)
	request(200, 0, question...)
	for _, command := range []string{"/chatai on", "/chatai off", "/chatai add 200", "/chatai del 200"} {
		request(200, 100, bot.Text(command))
		request(200, 0, bot.Text(command))
	}
	request(cfg.Admin, 0, bot.Text("/chatai on"))
	if len(api.sent) != 0 || len(api.refs) != 0 {
		t.Fatal("unauthorized activity")
	}
	if _, err := os.Stat(cfg.ConfigPath); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	request(cfg.Admin, 300, question...)
	if len(api.refs) != 1 {
		t.Fatal("admin denied")
	}
	request(cfg.Admin, 100, bot.Text("/chatai on"))
	request(200, 100, question...)
	if len(api.refs) != 2 || api.refs[1].Peer != 100 {
		t.Fatal("group member denied")
	}
	request(cfg.Admin, 100, bot.Text("/chatai off"))
	request(201, 100, question...)
	if len(api.refs) != 2 {
		t.Fatal("group access remained enabled")
	}
	request(cfg.Admin, 0, bot.Text("/chatai add 201"))
	request(201, 100, question...)
	if len(api.refs) != 3 {
		t.Fatal("whitelisted user denied")
	}
	request(201, 0, question...)
	limited := api.last(t)
	if len(limited) != 2 || limited[0].Seq != 1 || !strings.HasPrefix(limited[1].Text, "已超出个人 RPM") {
		t.Fatal(limited)
	}
	before := len(api.sent)
	request(201, 100, bot.Text("/chatai on"))
	if len(api.sent) != before {
		t.Fatal("non-admin changed permissions")
	}
	request(cfg.Admin, 100, bot.Text("/chatai del "), bot.Mention(201))
	request(cfg.Admin, 100, bot.Text("/chatai add "), bot.Mention(1234567890))
	request(cfg.Admin, 0, bot.Text("/chatai add "), bot.Mention(202))
	request(cfg.Admin, 101, bot.Text("/chatai on"))
	if err := base.LoadConfig(cfg.ConfigPath); err != nil {
		t.Fatal(err)
	}
	chat := &base.Config.Plugins.ChatAI
	if !slices.Equal(chat.GroupWhitelist, []int64{101}) || !slices.Equal(chat.UserWhitelist, []int64{1234567890}) {
		t.Fatalf("reloaded group and user whitelists = %v and %v", chat.GroupWhitelist, chat.UserWhitelist)
	}
	request(1234567890, 0, question...)
	if len(api.refs) != 4 || api.refs[3].Scene != bot.Friend {
		t.Fatal("private access lost")
	}
}

func TestChatAIGroupProviderSwitches(t *testing.T) {
	cfg := useChatTestConfig(t)
	chat := &cfg.Plugins.ChatAI
	chat.GroupWhitelist = []int64{100, 101}
	chat.UserWhitelist = []int64{333}
	chat.Gemini.Enable = true
	chat.Gemini.ArgsMap = map[string]string{"flash": "/custom", "pro": "/gp", "image": "/gi"}
	chat.Grok.Enable = true
	chat.Grok.Args = []string{"/gr"}
	chat.Grok.APIKey = "test"
	chat.ChatGPT.Enable = true
	chat.ChatGPT.Args = []string{"/c"}
	chat.QWen.Enable = true
	chat.QWen.Args = []string{"/q"}
	chat.Github.Enable = true
	chat.Github.ArgsMap = map[string]string{"4o": "/4o"}
	registered, err := newChatAIPlugin()
	if err != nil {
		t.Fatal(err)
	}
	c := registered.Handler.(*ChatAI)
	api := &chatAPI{}
	message := func(user, group int64, text string) *bot.Message {
		m := &bot.Message{Scene: bot.Group, GroupID: group, UserID: user, Seq: 55, Segments: []bot.Segment{bot.Text(text)}}
		if group == 0 {
			m.Scene = bot.Friend
		}
		m.Parse()
		return m
	}
	set := func(group int64, cmd string) {
		t.Helper()
		before := len(api.sent)
		c.ReceiveMessage(message(cfg.Admin, group, "/chatai "+cmd), api.session(t))
		if len(api.sent) != before+1 || api.last(t)[0].Seq != 55 || !strings.Contains(api.last(t)[1].Text, "本群") {
			t.Fatalf("failed %s: %v", cmd, api.sent)
		}
	}
	check := func(user, group int64, cmd string, want bool) {
		t.Helper()
		if got := c.chatAccessAllowed(message(user, group, cmd)); got != want {
			t.Errorf("user %d group %d %s access %v, want %v", user, group, cmd, got, want)
		}
	}
	c.ReceiveMessage(message(333, 100, "/chatai grok off"), api.session(t))
	c.ReceiveMessage(message(cfg.Admin, 0, "/chatai gemini on"), api.session(t))
	if len(api.sent) != 0 {
		t.Fatal("unauthorized group change")
	}
	c.ReceiveMessage(message(cfg.Admin, 100, "/chatai unknown off"), api.session(t))
	if !strings.Contains(api.last(t)[1].Text, "gemini") || len(chat.GroupProviders) != 0 {
		t.Fatal("unknown provider should show usage only")
	}

	set(100, "grok off")
	check(200, 100, "/gr", false)
	check(200, 101, "/gr", true)
	check(200, 100, "/custom", true)
	check(cfg.Admin, 100, "/gr", true)
	check(333, 100, "/gr", true)
	check(333, 0, "/gr", true)
	check(200, 0, "/gr", false)
	set(102, "Gemini on")
	for _, cmd := range []string{"/custom", "/gp", "/gi"} {
		check(200, 102, cmd, true)
	}
	check(200, 102, "/gr", false)
	check(200, 103, "/custom", false)
	if err := base.LoadConfig(cfg.ConfigPath); err != nil {
		t.Fatal(err)
	}
	check(200, 100, "/gr", false)
	check(200, 102, "/gp", true)
	for _, cmd := range []string{"/aihelp", "/ai帮助"} {
		c.ReceiveMessage(message(210, 102, cmd), api.session(t))
		text := api.last(t)[0].Text
		if !strings.Contains(text, "/custom") || strings.Contains(text, "/gr") || strings.Contains(text, "ChatGPT") {
			t.Fatal(text)
		}
		c.limits = chatRateLimits{}
	}
	// A denied request cannot start a quote lookup or consume the user's RPM.
	before := len(api.sent)
	for _, cmd := range []string{"/gr", "/custom"} {
		m := message(200, 102, cmd+" question")
		m.Segments = append([]bot.Segment{bot.Reply(42)}, m.Segments...)
		m.Parse()
		c.ReceiveMessage(m, api.session(t))
	}
	if len(api.refs) != 1 || len(api.sent) != before+1 || !strings.Contains(api.last(t)[1].Text, "引用消息") {
		t.Fatalf("unexpected lookups or replies: %v %v", api.refs, api.sent)
	}
	for provider, cmd := range map[string]string{"chatgpt": "/c", "qwen": "/q", "github": "/4o", "grok": "/gr"} {
		check(200, 102, cmd, false)
		set(102, provider+" on")
		check(200, 102, cmd, true)
		set(102, provider+" off")
		check(200, 102, cmd, false)
		check(200, 102, "/custom", true)
	}
	set(102, "off")
	set(100, "on")
	check(200, 102, "/custom", false)
	check(200, 100, "/gr", true)
	set(100, "gemini off")
	set(100, "off")
	if err := base.LoadConfig(cfg.ConfigPath); err != nil {
		t.Fatal(err)
	}
	check(200, 100, "/gr", false)
	check(200, 101, "/gr", true)
	if len(base.Config.Plugins.ChatAI.GroupProviders) != 0 {
		t.Fatal("group override survived reset")
	}
}

func TestChatAIWhitelistWriteFailureKeepsPriorAccess(t *testing.T) {
	cfg := useChatTestConfig(t)
	cfg.ConfigPath = filepath.Join(cfg.ConfigPath, "missing-parent", "config.json")
	cfg.Plugins.ChatAI.GroupWhitelist = []int64{100, 101}
	cfg.Plugins.ChatAI.GroupProviders = map[int64]map[string]bool{100: {"grok": false}}
	if err := cfg.SetChatAIGroupProvider(100, "gemini", false); err == nil {
		t.Fatal("expected save error")
	}
	if err := cfg.SetChatAIWhitelist(true, 100, false); err == nil {
		t.Fatal("expected a configuration write failure")
	}
	if group := cfg.Plugins.ChatAI.GroupProviders[100]; len(group) != 1 || group["grok"] || !chatProviderAllowed(chatTestOrigin(), "gemini") || chatProviderAllowed(chatTestOrigin(), "grok") {
		t.Fatal("failed save changed provider overrides")
	}
	if !slices.Equal(cfg.Plugins.ChatAI.GroupWhitelist, []int64{100, 101}) {
		t.Fatalf("failed save changed group access: %v", cfg.Plugins.ChatAI.GroupWhitelist)
	}
}

func TestChatAIRateLimitsChargeBothBucketsOnlyOnAcceptance(t *testing.T) {
	cfg := useChatTestConfig(t)
	cfg.Plugins.ChatAI.UserRPM = 3
	cfg.Plugins.ChatAI.GroupRPM = 10
	plugin, err := newChatAIPlugin()
	if err != nil {
		t.Fatal(err)
	}
	limits := &plugin.Handler.(*ChatAI).limits
	start := time.Unix(1000, 0)
	check := func(seconds int, user, group int64, wantUser, wantGroup int) {
		t.Helper()
		kind := bot.Group
		if group == 0 {
			kind = bot.Friend
		}
		message := &bot.Message{Scene: kind, UserID: user, GroupID: group}
		userWait, groupWait := limits.take(message, start.Add(time.Duration(seconds)*time.Second))
		if userWait != time.Duration(wantUser)*time.Second || groupWait != time.Duration(wantGroup)*time.Second {
			t.Fatalf("at %ds, user %d, group %d: waits %s and %s, want %ds and %ds", seconds, user, group, userWait, groupWait, wantUser, wantGroup)
		}
	}

	check(0, 10, 10, 0, 0)
	check(0, 10, 20, 0, 0)
	check(0, 10, 0, 0, 0)
	check(0, 10, 10, 20, 0) // Personal quota spans groups and private chats.

	// The denied request left nine slots in group 10.
	for user := int64(11); user <= 13; user++ {
		for range 3 {
			check(0, user, 10, 0, 0)
		}
	}
	check(0, 10, 10, 20, 6)
	check(0, 14, 10, 0, 6)
	for range 3 {
		check(0, 14, 20, 0, 0) // The denied group did not charge this user.
	}

	check(5, 15, 10, 0, 1)
	check(6, 15, 10, 0, 0)
	check(6, 15, 10, 0, 6)
	check(19, 10, 0, 1, 0)
	check(20, 10, 0, 0, 0)
	check(20, 10, 0, 20, 0)
}

func TestChatAIGroupRateLimitRepliesToCommand(t *testing.T) {
	cfg := useChatTestConfig(t)
	cfg.Plugins.ChatAI.GroupWhitelist = []int64{100}
	for _, test := range []struct {
		scope    string
		userWait time.Duration
	}{
		{"群聊", 0},
		{"个人和群聊", 20 * time.Second},
	} {
		t.Run(test.scope, func(t *testing.T) {
			start := time.Now()
			groupWait := 6 * time.Second
			plugin := &ChatAI{FullArgs: []string{"/q"}, limits: chatRateLimits{userRPM: 3, groupRPM: 10}}
			for i := range 10 {
				user := int64(300 + i)
				if test.userWait > 0 && i < 3 {
					user = 200
				}
				plugin.limits.take(&bot.Message{Scene: bot.Group, GroupID: 100, UserID: user}, start)
			}
			api := &chatAPI{}
			plugin.ReceiveMessage(chatTestOrigin(), api.session(t))
			elapsed := time.Since(start)
			parts := api.last(t)
			if len(api.sent) != 1 || len(parts) != 2 || parts[0].Seq != 300 {
				t.Fatal(api.sent)
			}
			var seconds int
			text := parts[1].Text
			_, err := fmt.Sscanf(text, "已超出"+test.scope+" RPM，还需等待 %d 秒。", &seconds)
			want := max(test.userWait, groupWait)
			wait := time.Duration(seconds) * time.Second
			if err != nil || wait > want || wait < want-elapsed {
				t.Fatalf("incorrect wait notice %q for %s remaining (elapsed %s)", text, want, elapsed)
			}
		})
	}
}
