package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/client"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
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
	send := make(chan []byte, 8)
	request := func(userID, groupID int64, segments ...cqcode.ArrayMessage) {
		kind := "private"
		if groupID != 0 {
			kind = "group"
		}
		cleaned, command := client.CleanMessage(segments)
		plugin.ReceiveMessage(&structs.MessageStruct{MessageType: kind, UserId: userID, GroupId: groupID, MessageId: 1,
			CleanMessage: cleaned, Command: command}, send)
	}
	question := []cqcode.ArrayMessage{*cqcode.Reply("42"), *cqcode.Text("/q 继续")}
	request(200, 100, question...)
	request(200, 0, question...)
	for _, command := range []string{"/chatai on", "/chatai off", "/chatai add 200", "/chatai del 200"} {
		request(200, 100, *cqcode.Text(command))
		request(200, 0, *cqcode.Text(command))
	}
	request(cfg.Admin, 0, *cqcode.Text("/chatai on"))
	if len(send) != 0 {
		t.Fatal("unauthorized request or private group toggle emitted an action")
	}
	if _, err := os.Stat(cfg.ConfigPath); !os.IsNotExist(err) {
		t.Fatalf("unauthorized request wrote config: %v", err)
	}
	request(cfg.Admin, 300, question...)
	if got := readChatTestAction(t, send); got.Action != "get_msg" {
		t.Fatalf("config admin could not use ChatAI in a disabled group: %#v", got)
	}
	request(cfg.Admin, 100, *cqcode.Text("/chatai on"))
	readChatTestAction(t, send)
	request(200, 100, question...)
	lookup := readChatTestAction(t, send)
	if lookup.Action != "get_msg" {
		t.Fatalf("whitelisted group did not admit its member: %#v", lookup)
	}
	request(cfg.Admin, 100, *cqcode.Text("/chatai off"))
	readChatTestAction(t, send)
	request(201, 100, question...)
	plugin.ReceiveEcho(chatTestMessageEcho(lookup, 200, []cqcode.ArrayMessage{*cqcode.Text("先前的问题")}), send)
	if len(send) != 0 {
		t.Fatal("turning off group access still allowed a new or pending request")
	}
	request(cfg.Admin, 0, *cqcode.Text("/chatai add 201"))
	readChatTestAction(t, send)
	request(201, 100, question...)
	if got := readChatTestAction(t, send); got.Action != "get_msg" {
		t.Fatalf("whitelisted user could not bypass a disabled group: %#v", got)
	}
	request(201, 0, question...)
	limited := readChatTestAction(t, send)
	if limited.Action != "send_msg" || len(limited.Params.Message) != 2 || limited.Params.Message[0].Type != "reply" || limited.Params.Message[0].Data["id"] != "1" ||
		!strings.HasPrefix(fmt.Sprint(limited.Params.Message[1].Data["text"]), "已超出个人 RPM") {
		t.Fatalf("switching to private chat did not report the personal limit: %#v", limited)
	}
	request(201, 100, *cqcode.Text("/chatai on"))
	if len(send) != 0 {
		t.Fatal("whitelist membership granted admin access")
	}
	request(cfg.Admin, 100, *cqcode.Text("/chatai del "), *cqcode.At("201"))
	readChatTestAction(t, send)
	request(cfg.Admin, 100, *cqcode.Text("/chatai add "), cqcode.ArrayMessage{Type: "at", Data: map[string]any{"qq": float64(1234567890)}})
	readChatTestAction(t, send)
	request(cfg.Admin, 0, *cqcode.Text("/chatai add "), *cqcode.At("202"))
	readChatTestAction(t, send)
	request(cfg.Admin, 101, *cqcode.Text("/chatai on"))
	readChatTestAction(t, send)
	if err := base.LoadConfig(cfg.ConfigPath); err != nil {
		t.Fatal(err)
	}
	chat := &base.Config.Plugins.ChatAI
	if !slices.Equal(chat.GroupWhitelist, []int64{101}) || !slices.Equal(chat.UserWhitelist, []int64{1234567890}) {
		t.Fatalf("reloaded group and user whitelists = %v and %v", chat.GroupWhitelist, chat.UserWhitelist)
	}
	request(1234567890, 0, question...)
	if got := readChatTestAction(t, send); got.Action != "get_msg" {
		t.Fatalf("persisted whitelisted user could not use ChatAI in private: %#v", got)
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
		kind := "group"
		if step.group == 0 {
			kind = "private"
		}
		message := &structs.MessageStruct{MessageType: kind, UserId: step.user, GroupId: step.group}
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
			send := make(chan []byte, 2)
			plugin.ReceiveMessage(chatTestOrigin(), send)
			elapsed := time.Since(start)
			action := readChatTestAction(t, send)
			if action.Action != "send_msg" || len(action.Params.Message) != 2 || action.Params.Message[0].Type != "reply" ||
				action.Params.Message[0].Data["id"] != "300" || action.Params.Message[1].Type != "text" || len(send) != 0 {
				t.Fatalf("expected one direct reply to the rate limited command: %#v", action)
			}
			var seconds int
			text, _ := action.Params.Message[1].Data["text"].(string)
			_, err := fmt.Sscanf(text, "已超出"+test.scope+" RPM，还需等待 %d 秒。", &seconds)
			want := max(test.userWait, groupWait)
			wait := time.Duration(seconds) * time.Second
			if err != nil || wait > want || wait < want-elapsed {
				t.Fatalf("incorrect wait notice %q for %s remaining (elapsed %s)", text, want, elapsed)
			}
		})
	}
}
