package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/client"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func useChatTestConfig(t *testing.T) *base.Configuration {
	t.Helper()
	previous := base.Config
	cfg := &base.Configuration{Admin: 1, Address: "ws://localhost:3001", ConfigPath: filepath.Join(t.TempDir(), "config.json")}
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
	request(201, 100, *cqcode.Text("/chatai on"))
	if len(send) != 0 {
		t.Fatal("switching to private chat bypassed the user bucket or whitelist membership granted admin access")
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
		want        bool
	}{
		{0, 10, 10, true},
		{0, 10, 20, false}, // The user bucket spans groups.
		{0, 11, 10, true},
		{0, 12, 10, true},
		{0, 13, 10, false},
		{0, 13, 20, true}, // The denied group did not charge this user.
		{0, 14, 20, true},
		{0, 15, 20, true}, // The denied user did not charge this group.
		{19, 16, 10, false},
		{20, 16, 10, true},
		{59, 10, 0, false},
		{60, 10, 0, true},
	} {
		kind := "group"
		if step.group == 0 {
			kind = "private"
		}
		message := &structs.MessageStruct{MessageType: kind, UserId: step.user, GroupId: step.group}
		if got := limits.allow(message, start.Add(time.Duration(step.seconds)*time.Second)); got != step.want {
			t.Fatalf("at %ds, user %d, group %d: allowed %t, want %t", step.seconds, step.user, step.group, got, step.want)
		}
	}
}
