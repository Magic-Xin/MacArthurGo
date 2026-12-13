package plugins

import (
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

const (
	chatReplyTimeout    = 2 * time.Minute
	maxChatReplies      = 128
	maxChatForwardBytes = 512 << 10
)

type chatQuote struct {
	source    *structs.MessageStruct
	turns     []chatai.Turn
	sources   []*structs.MessageStruct
	forwarded bool
}

type chatReply struct {
	origin    structs.MessageStruct
	messageID int64
	expires   time.Time
}

func (c *ChatAI) beginChatReply(origin *structs.MessageStruct, send chan<- []byte) bool {
	for _, segment := range origin.CleanMessage {
		if segment.Type != "reply" {
			continue
		}
		id, err := strconv.ParseInt(fmt.Sprint(segment.Data["id"]), 10, 64)
		if err != nil || id == 0 {
			send <- essentials.SendMsg(origin, "引用消息 ID 无效", nil, false, true, "")
			return true
		}
		pending := chatReply{origin: *origin, messageID: id, expires: time.Now().Add(chatReplyTimeout)}
		c.queueChatReply(pending, send)
		return true
	}
	return false
}

func (c *ChatAI) queueChatReply(pending chatReply, send chan<- []byte) {
	echo := fmt.Sprintf("chataireply|%d", chatActionSequence.Add(1))
	c.replyMu.Lock()
	if c.replies == nil {
		c.replies = make(map[string]chatReply)
	}
	for key, value := range c.replies {
		if time.Now().After(value.expires) {
			delete(c.replies, key)
		}
	}
	if len(c.replies) >= maxChatReplies {
		c.replyMu.Unlock()
		send <- essentials.SendMsg(&pending.origin, "引用查询任务已满，请稍后重试", nil, false, true, "")
		return
	}
	c.replies[echo] = pending
	c.replyMu.Unlock()
	send <- essentials.SendAction("get_msg", structs.GetMsg{Id: pending.messageID, GroupID: pending.origin.GroupId, UserID: pending.origin.UserId}, echo)
}

func (c *ChatAI) receiveChatReply(echo *structs.EchoMessageStruct, send chan<- []byte) {
	if echo.Status == "async" {
		return
	}
	c.replyMu.Lock()
	pending, ok := c.replies[echo.Echo]
	delete(c.replies, echo.Echo)
	c.replyMu.Unlock()
	if !ok || time.Now().After(pending.expires) {
		return
	}
	if !chatAccessAllowed(&pending.origin) {
		return
	}
	fail := func(text string) {
		send <- essentials.SendMsg(&pending.origin, text, nil, false, true, "")
	}
	if echo.Status != "ok" || echo.Retcode != 0 {
		fail("获取引用消息失败，请稍后重试")
		return
	}
	if echo.Data.MessageId != pending.messageID {
		fail("获取引用消息失败：消息 ID 不匹配")
		return
	}
	if (echo.Data.MessageType != "" && echo.Data.MessageType != pending.origin.MessageType) ||
		(pending.origin.MessageType == "group" && echo.Data.GroupId != 0 && echo.Data.GroupId != pending.origin.GroupId) {
		fail("引用消息不在当前会话")
		return
	}
	source := chatQuotedSource(echo)
	source.MessageId = pending.messageID
	_, isForward := chatForwardCard(echo.Data.Message)
	if !isForward {
		role := chatSenderRole(echo.Data.Sender.UserId, chatSelfID(&pending.origin))
		c.answerMessage(&pending.origin, &chatQuote{source: source, turns: []chatai.Turn{{Role: role, Content: echo.Data.Message}}}, send)
		return
	}
	// Only the sender of the outer message returned by get_msg is authoritative.
	// Names and QQ numbers inside a merged forward can be forged.
	selfID := chatSelfID(&pending.origin)
	if selfID == 0 || echo.Data.Sender.UserId != selfID {
		fail("只支持获取 bot 发出的合并转发")
		return
	}
	quote, err := c.restoreConversation(&pending.origin, pending.messageID)
	if err != nil || quote == nil {
		fail("这条合并转发没有可用的本地对话记录，可能已过期。")
		return
	}
	c.answerMessage(&pending.origin, quote, send)
}

func chatSelfID(origin *structs.MessageStruct) int64 {
	if origin.SelfId > 0 {
		return origin.SelfId
	}
	botID, _ := essentials.Info.Account()
	selfID, _ := strconv.ParseInt(botID, 10, 64)
	return selfID
}

func chatSenderRole(senderID, selfID int64) chatai.Role {
	if selfID != 0 && senderID == selfID {
		return chatai.RoleAssistant
	}
	return chatai.RoleUser
}

// Both native forward segments and QQ multimsg JSON cards occur in get_msg.
func chatForwardCard(message []cqcode.ArrayMessage) (string, bool) {
	for _, segment := range message {
		if segment.Type == "forward" {
			id, _ := segment.Data["id"].(string)
			return id, true
		}
		if segment.Type == "json" {
			data, _ := segment.Data["data"].(string)
			var card struct {
				App  string `json:"app"`
				Meta struct {
					Detail struct {
						ResID string `json:"resid"`
					} `json:"detail"`
				} `json:"meta"`
			}
			if len(data) <= maxChatForwardBytes && json.Unmarshal([]byte(data), &card) == nil && card.App == "com.tencent.multimsg" {
				return card.Meta.Detail.ResID, true
			}
		}
	}
	return "", false
}
