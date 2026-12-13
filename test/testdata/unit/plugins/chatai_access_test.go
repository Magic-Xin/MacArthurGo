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

func TestChatAIWhitelistWriteFailureKeepsPriorAccess(t *testing.T) {
	cfg := useChatTestConfig(t)
	cfg.ConfigPath = filepath.Join(cfg.ConfigPath, "missing-parent", "config.json")
	cfg.Plugins.ChatAI.GroupWhitelist = []int64{100, 101}
	if err := cfg.SetChatAIWhitelist(true, 100, false); err == nil {
		t.Fatal("expected a configuration write failure")
	}
	if !slices.Equal(cfg.Plugins.ChatAI.GroupWhitelist, []int64{100, 101}) {
		t.Fatalf("failed save changed group access: %v", cfg.Plugins.ChatAI.GroupWhitelist)
	}
}

func TestChatAIRateLimitsChargeBothBucketsOnlyOnAcceptance(t *testing.T) {
	var limits chatRateLimits
	start := time.Unix(1000, 0)
	for _, step := range []struct {
		seconds     int
		user, group int64
		userWait    int
		groupWait   int
	}{
		{0, 10, 10, 0, 0},
		{0, 10, 20, 60, 0}, // The user bucket spans groups.
		{0, 11, 10, 0, 0},
		{0, 12, 10, 0, 0},
		{0, 10, 10, 60, 20}, // Both buckets are depleted.
		{0, 13, 10, 0, 20},
		{0, 13, 20, 0, 0}, // The denied group did not charge this user.
		{0, 14, 20, 0, 0},
		{0, 15, 20, 0, 0}, // The denied user did not charge this group.
		{19, 16, 10, 0, 1},
		{20, 16, 10, 0, 0},
		{59, 10, 0, 1, 0},
		{60, 10, 0, 0, 0},
	} {
		kind := bot.Group
		if step.group == 0 {
			kind = "friend"
		}
		message := &bot.Message{Scene: kind, UserID: step.user, GroupID: step.group}
		userWait, groupWait := limits.take(message, start.Add(time.Duration(step.seconds)*time.Second))
		if userWait != time.Duration(step.userWait)*time.Second || groupWait != time.Duration(step.groupWait)*time.Second {
			t.Fatalf("at %ds, user %d, group %d: waits %s and %s, want %ds and %ds", step.seconds, step.user, step.group, userWait, groupWait, step.userWait, step.groupWait)
		}
	}
}

func TestChatAIGroupRateLimitRepliesToCommand(t *testing.T) {
	cfg := useChatTestConfig(t)
	cfg.Plugins.ChatAI.GroupWhitelist = []int64{100}
	for _, test := range []struct {
		scope    string
		userWait time.Duration
	}{
		{"群聊", 0},
		{"个人和群聊", 40 * time.Second},
	} {
		t.Run(test.scope, func(t *testing.T) {
			start := time.Now()
			groupWait := 15 * time.Second
			plugin := &ChatAI{FullArgs: []string{"/q"}, limits: chatRateLimits{
				refillAt: map[chatRateKey]time.Time{
					{id: 200}:              start.Add(test.userWait),
					{id: 100, group: true}: start.Add(40*time.Second + groupWait),
				},
			}}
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
