package plugins

import (
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

const (
	chatReplyTimeout       = 2 * time.Minute
	maxChatReplies         = 128
	maxChatForwardBytes    = 512 << 10
	maxChatForwardNodes    = 100
	maxChatForwardSegments = 1000
	maxChatForwardDepth    = 4
	maxChatForwardImages   = 10
)

type chatQuote struct {
	source *structs.MessageStruct
	turns  []chatai.Turn
}

type chatReply struct {
	origin    structs.MessageStruct
	messageID int64
	quote     *chatQuote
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
		c.queueChatReply(pending, "get_msg", structs.GetMsg{Id: id}, send)
		return true
	}
	return false
}

func (c *ChatAI) queueChatReply(pending chatReply, action string, params any, send chan<- []byte) {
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
	send <- essentials.SendAction(action, params, echo)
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
	fail := func(text string) {
		send <- essentials.SendMsg(&pending.origin, text, nil, false, true, "")
	}
	if echo.Status != "ok" || echo.Retcode != 0 {
		fail("获取引用消息失败，请稍后重试")
		return
	}
	if pending.quote != nil {
		turns, err := chatForwardContent(echo.RawData, pending.quote.source.UserId)
		if err != nil {
			fail("无法读取合并转发：" + err.Error())
			return
		}
		pending.quote.turns = turns
		c.answerMessage(&pending.origin, pending.quote, send)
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
	forwardID, isForward := chatForwardCard(echo.Data.Message)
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
	if forwardID == "" || len(forwardID) > 1024 {
		fail("合并转发 ID 无效")
		return
	}
	// Preserve the original card as the first node of the outgoing forward.
	source.CleanMessage = []cqcode.ArrayMessage{{Type: "forward", Data: map[string]any{"id": forwardID}}}
	pending.quote = &chatQuote{source: source}
	c.queueChatReply(pending, "get_forward_msg", struct {
		MessageID string `json:"message_id"`
	}{forwardID}, send)
}

func chatSelfID(origin *structs.MessageStruct) int64 {
	botID, _ := essentials.Info.Account()
	selfID, _ := strconv.ParseInt(botID, 10, 64)
	if selfID == 0 {
		selfID = origin.SelfId
	}
	return selfID
}

func chatSenderRole(senderID, selfID int64) chatai.Role {
	if selfID != 0 && senderID == selfID {
		return chatai.RoleAssistant
	}
	return chatai.RoleUser
}

// Both native forward segments and QQ multimsg JSON cards occur in get_msg.
func chatForwardID(message []cqcode.ArrayMessage) string {
	id, _ := chatForwardCard(message)
	return id
}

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

type chatForwardMessage struct {
	Sender struct {
		UserID   json.Number `json:"user_id"`
		Nickname string      `json:"nickname"`
		Card     string      `json:"card"`
	} `json:"sender"`
	Content []cqcode.ArrayMessage `json:"content"`
	Message []cqcode.ArrayMessage `json:"message"`
}

// Decode only bounded inline content. Never fetch a nested forward resource:
// even a card sent by the bot can contain someone else's embedded forward.
func chatForwardContent(raw json.RawMessage, selfID int64) ([]chatai.Turn, error) {
	if len(raw) == 0 || len(raw) > maxChatForwardBytes {
		return nil, errors.New("内容为空或超过 512 KiB 限制")
	}
	var data struct {
		Messages []chatForwardMessage `json:"messages"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, errors.New("消息格式无效")
	}
	if len(data.Messages) == 0 || len(data.Messages) > maxChatForwardNodes {
		return nil, errors.New("消息为空或超过 100 条限制")
	}
	var turns []chatai.Turn
	segments, images, nodes := 0, 0, 0
	var walk func([]cqcode.ArrayMessage, int64, int) error
	walk = func(items []cqcode.ArrayMessage, senderID int64, depth int) error {
		if depth > maxChatForwardDepth {
			return errors.New("嵌套超过 4 层限制")
		}
		nodes++
		if nodes > maxChatForwardNodes {
			return errors.New("消息超过 100 条限制")
		}
		var content []cqcode.ArrayMessage
		flush := func() {
			if len(content) > 0 {
				turns = append(turns, chatai.Turn{Role: chatSenderRole(senderID, selfID), Content: content})
				content = nil
			}
		}
		for _, item := range items {
			segments++
			if segments > maxChatForwardSegments {
				return errors.New("消息段超过 1000 条限制")
			}
			switch item.Type {
			case "text":
				if text, ok := item.Data["text"].(string); ok && text != "" {
					content = append(content, *cqcode.Text(text))
				}
			case "image":
				images++
				if images > maxChatForwardImages {
					return errors.New("图片超过 10 张限制")
				}
				content = append(content, item)
			case "node":
				flush()
				nested, err := json.Marshal(item.Data)
				if err != nil {
					return errors.New("嵌套消息格式无效")
				}
				var node struct {
					UIN     json.Number           `json:"uin"`
					UserID  json.Number           `json:"user_id"`
					Content []cqcode.ArrayMessage `json:"content"`
				}
				if json.Unmarshal(nested, &node) != nil {
					return errors.New("嵌套消息格式无效")
				}
				id, _ := node.UserID.Int64()
				if id == 0 {
					id, _ = node.UIN.Int64()
				}
				if err := walk(node.Content, id, depth+1); err != nil {
					return err
				}
			case "forward", "json":
				// No recursive resource requests or placeholder text in model input.
			}
		}
		flush()
		return nil
	}
	for _, message := range data.Messages {
		items := message.Content
		if len(items) == 0 {
			items = message.Message
		}
		id, _ := message.Sender.UserID.Int64()
		if err := walk(items, id, 0); err != nil {
			return nil, err
		}
	}
	return turns, nil
}
