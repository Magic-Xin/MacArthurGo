package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func chatAccessAllowed(message *structs.MessageStruct) bool {
	group := message.MessageType == "group"
	if message.UserId <= 0 || (group && message.GroupId <= 0) || (!group && message.MessageType != "private") {
		return false
	}
	cfg := base.Config
	cfg.Mutex.RLock()
	defer cfg.Mutex.RUnlock()
	chat := &cfg.Plugins.ChatAI
	return message.UserId == cfg.Admin || slices.Contains(chat.UserWhitelist, message.UserId) ||
		(group && slices.Contains(chat.GroupWhitelist, message.GroupId))
}

func manageChatAccess(message *structs.MessageStruct, send chan<- []byte) {
	cfg := base.Config
	group := message.MessageType == "group"
	if cfg.Admin <= 0 || message.UserId != cfg.Admin || (!group && message.MessageType != "private") {
		return
	}
	reply := func(text string) {
		send <- essentials.SendMsg(message, text, nil, false, true, "")
	}
	args := chatAccessArgs(message.CleanMessage, group)
	if len(args) == 1 && (args[0] == "on" || args[0] == "off") {
		if !group || message.GroupId <= 0 {
			return
		}
		enabled := args[0] == "on"
		if err := cfg.SetChatAIWhitelist(true, message.GroupId, enabled); err != nil {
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

func chatAccessArgs(message []cqcode.ArrayMessage, group bool) []string {
	var args []string
	for _, segment := range message {
		switch segment.Type {
		case "reply":
		case "text":
			text, _ := segment.Data["text"].(string)
			args = append(args, strings.Fields(text)...)
		case "at":
			if !group || len(args) != 1 || (args[0] != "add" && args[0] != "del") {
				return nil
			}
			qq := segment.Data["qq"]
			if number, ok := qq.(float64); ok {
				args = append(args, strconv.FormatFloat(number, 'f', -1, 64))
			} else {
				args = append(args, fmt.Sprint(qq))
			}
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
func (limits *chatRateLimits) take(message *structs.MessageStruct, now time.Time) (userWait, groupWait time.Duration) {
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
	user := chatRateKey{id: message.UserId}
	userWait = max(0, limits.refillAt[user].Sub(now))
	group := chatRateKey{id: message.GroupId, group: true}
	isGroup := message.MessageType == "group"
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
