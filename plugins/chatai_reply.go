package plugins

import (
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/chatai"
	"encoding/json"
	"errors"
)

const maxChatForwardBytes = 512 << 10

type chatQuote struct {
	turns     []chatai.Turn
	sources   []*bot.Message
	forwarded bool
}

func (c *ChatAI) beginChatReply(origin *bot.Message, send bot.Session) bool {
	for _, part := range origin.Args {
		if part.Type != bot.ReplyKind {
			continue
		}
		source, err := send.Lookup(origin, part.Seq)
		if !c.chatAccessAllowed(origin) {
			return true
		}
		if err != nil || source.Seq != part.Seq || source.Scene != origin.Scene || source.GroupID != origin.GroupID {
			send.Reply(origin, bot.Text("获取引用消息失败，请稍后重试"))
			return true
		}
		if !chatForwardCard(source.Segments) {
			source.Args = source.Segments
			role := chatSenderRole(source.UserID, origin.SelfID)
			c.answerMessage(origin, &chatQuote{sources: []*bot.Message{&source}, turns: []chatai.Turn{{Role: role, Content: source.Segments}}}, send)
			return true
		}
		if origin.SelfID <= 0 || source.UserID != origin.SelfID {
			send.Reply(origin, bot.Text("只支持获取 bot 发出的合并转发"))
			return true
		}
		quote, err := c.restoreConversation(origin, part.Seq, send)
		if !c.chatAccessAllowed(origin) || send.Ctx.Err() != nil {
			return true
		}
		if errors.Is(err, errChatImageUnavailable) {
			send.Reply(origin, bot.Text("无法获取原图，请重新发送图片后再试。"))
			return true
		}
		if err != nil || quote == nil {
			send.Reply(origin, bot.Text("这条合并转发没有可用的本地对话记录，可能已过期。"))
			return true
		}
		c.answerMessage(origin, quote, send)
		return true
	}
	return false
}

func chatSenderRole(senderID, selfID int64) chatai.Role {
	if selfID > 0 && senderID == selfID {
		return chatai.RoleAssistant
	}
	return chatai.RoleUser
}

func chatForwardCard(message []bot.Segment) bool {
	for _, s := range message {
		if s.Type == bot.ForwardKind {
			return true
		}
		if s.Type == bot.AppKind && len(s.JSON) <= maxChatForwardBytes {
			var card struct{ App string }
			if json.Unmarshal([]byte(s.JSON), &card) == nil && card.App == "com.tencent.multimsg" {
				return true
			}
		}
	}
	return false
}
