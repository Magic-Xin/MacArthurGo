package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Access checks and model dispatch must agree even with customized commands.
func (c *ChatAI) chatRoute(command string) (provider, model string) {
	if c.ChatGPT != nil && c.ChatGPT.Enabled && essentials.CheckArgumentArray(command, c.ChatGPT.Args) {
		return "chatgpt", ""
	}
	if c.QWen != nil && c.QWen.Enabled && essentials.CheckArgumentArray(command, c.QWen.Args) {
		return "qwen", ""
	}
	if c.Gemini != nil && c.Gemini.Enabled {
		if key, ok := essentials.CheckArgumentMap(command, c.Gemini.ArgsMap); ok {
			return "gemini", key
		}
	}
	if c.Grok.Enabled && essentials.CheckArgumentArray(command, c.Grok.Args) {
		return "grok", ""
	}
	if c.Github != nil && c.Github.Enabled {
		if key, ok := essentials.CheckArgumentMap(command, c.Github.ArgsMap); ok {
			return "github", key
		}
	}
	return "", ""
}

func chatAccessAllowed(message *bot.Message) bool {
	group := message.Scene == "group"
	if message.UserID <= 0 || (group && message.GroupID <= 0) || (!group && message.Scene != "friend") {
		return false
	}
	cfg := base.Config
	cfg.Mutex.RLock()
	defer cfg.Mutex.RUnlock()
	chat := &cfg.Plugins.ChatAI
	return message.UserID == cfg.Admin || slices.Contains(chat.UserWhitelist, message.UserID) ||
		(group && slices.Contains(chat.GroupWhitelist, message.GroupID))
}

func manageChatAccess(message *bot.Message, send bot.Session) {
	cfg := base.Config
	group := message.Scene == "group"
	if cfg.Admin <= 0 || message.UserID != cfg.Admin || (!group && message.Scene != "friend") {
		return
	}
	reply := func(text string) {
		send.Reply(message, bot.Text(text))
	}
	args := chatAccessArgs(message.Args, group)
	if len(args) == 1 && (args[0] == "on" || args[0] == "off") {
		if !group || message.GroupID <= 0 {
			return
		}
		enabled := args[0] == "on"
		if err := cfg.SetChatAIWhitelist(true, message.GroupID, enabled); err != nil {
			log.Printf("Save ChatAI group whitelist: %v", err)
			reply("保存 ChatAI 白名单失败")
			return
		}
		if enabled {
			reply("已在本群开启 ChatAI")
		} else {
			reply("已在本群关闭 ChatAI")
		}
		return
	}
	if len(args) != 2 || (args[0] != "add" && args[0] != "del") {
		reply("用法：/chatai on|off（群聊）或 /chatai add|del <QQ号或群内@用户>")
		return
	}
	target, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil || target <= 0 {
		reply("请指定有效的 QQ 号或 @ 一位群成员")
		return
	}
	if target == cfg.Admin {
		reply("配置管理员始终在 ChatAI 用户白名单中")
		return
	}
	add := args[0] == "add"
	if err := cfg.SetChatAIWhitelist(false, target, add); err != nil {
		log.Printf("Save ChatAI user whitelist: %v", err)
		reply("保存 ChatAI 白名单失败")
		return
	}
	if add {
		reply(fmt.Sprintf("已将 %d 加入 ChatAI 用户白名单", target))
	} else {
		reply(fmt.Sprintf("已将 %d 移出 ChatAI 用户白名单", target))
	}
}

func chatAccessArgs(message []bot.Segment, group bool) []string {
	var args []string
	for _, segment := range message {
		switch segment.Type {
		case "reply":
		case "text":
			text := segment.Text
			args = append(args, strings.Fields(text)...)
		case "mention":
			if !group || len(args) != 1 || (args[0] != "add" && args[0] != "del") {
				return nil
			}
			args = append(args, strconv.FormatInt(segment.UserID, 10))
		default:
			return nil
		}
	}
	return args
}

type chatRateKey struct {
	id    int64
	group bool
}

type chatRateLimits struct {
	mu         sync.Mutex
	refillAt   map[chatRateKey]time.Time
	lastPruned time.Time
}

// take consumes a request only if both applicable buckets have a token.
// When blocked, it returns the time until each depleted bucket can be used.
func (limits *chatRateLimits) take(message *bot.Message, now time.Time) (userWait, groupWait time.Duration) {
	limits.mu.Lock()
	defer limits.mu.Unlock()
	if limits.refillAt == nil {
		limits.refillAt = make(map[chatRateKey]time.Time)
	}
	if now.Sub(limits.lastPruned) >= time.Minute {
		for key, refillAt := range limits.refillAt {
			if !refillAt.After(now) {
				delete(limits.refillAt, key)
			}
		}
		limits.lastPruned = now
	}

	// refillAt is when a bucket would be full again with no more requests.
	deadline := now.Add(time.Minute)
	user := chatRateKey{id: message.UserID}
	userWait = max(0, limits.refillAt[user].Sub(now))
	group := chatRateKey{id: message.GroupID, group: true}
	isGroup := message.Scene == "group"
	var groupRefill time.Time
	if isGroup {
		refillAt := limits.refillAt[group]
		if refillAt.Before(now) {
			refillAt = now
		}
		groupRefill = refillAt.Add(time.Minute / 3)
		groupWait = max(0, groupRefill.Sub(deadline))
	}
	if userWait > 0 || groupWait > 0 {
		return userWait, groupWait
	}
	if isGroup {
		limits.refillAt[group] = groupRefill
	}
	limits.refillAt[user] = deadline
	return 0, 0
}
