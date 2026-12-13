package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vinta/pangu"
)

type ChatAI struct {
	historyTTL   time.Duration
	ChatGPT      *chatai.ChatGPT
	QWen         *chatai.QWen
	Gemini       *chatai.Gemini
	Github       *chatai.Github
	Args         []string
	FullArgs     []string
	groupForward bool
	panGu        bool
	limits       chatRateLimits
	replyMu      sync.Mutex
	replies      map[string]chatReply
}

var chatActionSequence atomic.Uint64

func registerChatAI() error {
	chatGPT := chatai.ChatGPT{
		Enabled: base.Config.Plugins.ChatAI.ChatGPT.Enable,
		Args:    base.Config.Plugins.ChatAI.ChatGPT.Args,
		Model:   base.Config.Plugins.ChatAI.ChatGPT.Model,
		ApiKey:  base.Config.Plugins.ChatAI.ChatGPT.APIKey,
	}
	qWen := chatai.QWen{
		Enabled: base.Config.Plugins.ChatAI.QWen.Enable,
		Args:    base.Config.Plugins.ChatAI.QWen.Args,
		Model:   base.Config.Plugins.ChatAI.QWen.Model,
		ApiKey:  base.Config.Plugins.ChatAI.QWen.APIKey,
	}
	gemini := chatai.Gemini{
		Enabled: base.Config.Plugins.ChatAI.Gemini.Enable,
		ArgsMap: map[string]string{
			"flash": base.Config.Plugins.ChatAI.Gemini.ArgsMap["flash"],
			"pro":   base.Config.Plugins.ChatAI.Gemini.ArgsMap["pro"],
			"image": base.Config.Plugins.ChatAI.Gemini.ArgsMap["image"],
		},
		ApiKey: base.Config.Plugins.ChatAI.Gemini.APIKey,
	}
	github := chatai.Github{
		Enabled: base.Config.Plugins.ChatAI.Github.Enable,
		ArgsMap: map[string]string{
			"4o":    base.Config.Plugins.ChatAI.Github.ArgsMap["4o"],
			"o1p":   base.Config.Plugins.ChatAI.Github.ArgsMap["o1p"],
			"o3m":   base.Config.Plugins.ChatAI.Github.ArgsMap["o3m"],
			"llama": base.Config.Plugins.ChatAI.Github.ArgsMap["llama"],
			"phi4":  base.Config.Plugins.ChatAI.Github.ArgsMap["phi4"],
			"r1":    base.Config.Plugins.ChatAI.Github.ArgsMap["r1"],
		},
		Token: base.Config.Plugins.ChatAI.Github.Token,
	}

	args := []string{"/aihelp", "/ai帮助"}

	var fullArgs []string
	fullArgs = append(fullArgs, args...)
	if chatGPT.Enabled {
		fullArgs = append(fullArgs, chatGPT.Args...)
	}
	if qWen.Enabled {
		fullArgs = append(fullArgs, qWen.Args...)
	}
	if gemini.Enabled {
		for _, v := range gemini.ArgsMap {
			fullArgs = append(fullArgs, v)
		}
	}
	if github.Enabled {
		for _, v := range github.ArgsMap {
			fullArgs = append(fullArgs, v)
		}
	}

	ttl := time.Duration(base.Config.Plugins.ChatAI.HistoryHours) * time.Hour
	if base.Config.Plugins.ChatAI.Enable && ttl > 0 {
		if err := essentials.InitConversations(); err != nil {
			return err
		}
	}
	chatAI := ChatAI{
		historyTTL:   ttl,
		ChatGPT:      &chatGPT,
		QWen:         &qWen,
		Gemini:       &gemini,
		Github:       &github,
		Args:         args,
		FullArgs:     fullArgs,
		groupForward: base.Config.Plugins.ChatAI.GroupForward,
		panGu:        base.Config.Plugins.ChatAI.PanGu,
	}
	plugin := &essentials.Plugin{
		Name:    "chatAI",
		Enabled: base.Config.Plugins.ChatAI.Enable,
		Args:    append(args, "/chatai"),
		Handler: &chatAI,
	}

	//go gemini.DeleteExpiredCache(3600, 1800)
	return essentials.Register(plugin)
}

func (c *ChatAI) ReceiveMessage(messageStruct *structs.MessageStruct, send chan<- []byte) {
	if messageStruct == nil {
		return
	}
	if messageStruct.Command == "/chatai" {
		manageChatAccess(messageStruct, send)
		return
	}
	if !essentials.CheckArgumentArray(messageStruct.Command, c.FullArgs) {
		return
	}

	if len(messageStruct.CleanMessage) < 1 {
		return
	}
	if !chatAccessAllowed(messageStruct) {
		return
	}
	userWait, groupWait := c.limits.take(messageStruct, time.Now())
	if userWait > 0 || groupWait > 0 {
		var scope string
		switch {
		case userWait > 0 && groupWait > 0:
			scope = "个人和群聊"
		case userWait > 0:
			scope = "个人"
		default:
			scope = "群聊"
		}
		seconds := (max(userWait, groupWait) + time.Second - 1) / time.Second
		text := fmt.Sprintf("已超出%s RPM，还需等待 %d 秒。", scope, seconds)
		send <- essentials.SendMsg(messageStruct, text, nil, false, true, "")
		return
	}
	if !essentials.CheckArgumentArray(messageStruct.Command, []string{"/aihelp", "/ai帮助"}) && c.beginChatReply(messageStruct, send) {
		return
	}
	c.answerMessage(messageStruct, nil, send)
}

func (c *ChatAI) answerMessage(messageStruct *structs.MessageStruct, quoted *chatQuote, send chan<- []byte) {
	message := messageStruct.CleanMessage
	var history []chatai.Turn
	if quoted != nil {
		history = quoted.turns
	}
	conversation := chatai.TextMessages(chatai.Conversation(history, message))

	var res []string
	if essentials.CheckArgumentArray(messageStruct.Command, c.ChatGPT.Args) && c.ChatGPT.Enabled {
		res = c.ChatGPT.RequireConversation(conversation)
	} else if essentials.CheckArgumentArray(messageStruct.Command, c.QWen.Args) && c.QWen.Enabled {
		res = c.QWen.RequireConversation(conversation)
	} else if key, ok := essentials.CheckArgumentMap(messageStruct.Command, c.Gemini.ArgsMap); ok && c.Gemini.Enabled {
		var model string
		switch key {
		case "flash":
			model = chatai.GeminiFlashModel
		case "pro":
			model = chatai.GeminiProModel
		case "image":
			model = chatai.GeminiImageModel
		default:
			return
		}
		res = c.Gemini.RequireConversation(message, history, model)
	} else if key, ok := essentials.CheckArgumentMap(messageStruct.Command, c.Github.ArgsMap); ok && c.Github.Enabled {
		switch key {
		case "4o":
			res = c.Github.RequireConversation(conversation, "gpt-4o")
		case "o1p":
			res = c.Github.RequireConversation(conversation, "o1-preview")
		case "o3m":
			res = c.Github.RequireConversation(conversation, "o3-mini")
		case "llama":
			res = c.Github.RequireConversation(conversation, "Meta-Llama-3.1-405B-Instruct")
		case "phi4":
			res = c.Github.RequireConversation(conversation, "Phi-4")
		case "r1":
			res = c.Github.RequireConversation(conversation, "DeepSeek-R1")
		default:
			return
		}
	} else if essentials.CheckArgumentArray(messageStruct.Command, []string{"/aihelp", "/ai帮助"}) {
		var text string
		if c.ChatGPT.Enabled {
			text += fmt.Sprintf("ChatGPT:\n%s: %s\n\n", c.ChatGPT.Model, c.ChatGPT.Args)
		}
		if c.QWen.Enabled {
			text += fmt.Sprintf("QWen:\n%s: %s\n\n", c.QWen.Model, c.QWen.Args)
		}
		if c.Gemini.Enabled {
			text += fmt.Sprintf("Gemini:\n%s: %s\n%s: %s\n%s: %s\nThinking: %s/%s 后可选 low、mid/medium、high，默认 medium；仅显示 answer，并标注思考等级。\n\n",
				chatai.GeminiFlashModel, c.Gemini.ArgsMap["flash"], chatai.GeminiImageModel, c.Gemini.ArgsMap["image"], chatai.GeminiProModel, c.Gemini.ArgsMap["pro"], c.Gemini.ArgsMap["pro"], c.Gemini.ArgsMap["flash"])
		}
		if c.Github.Enabled {
			text += fmt.Sprintf("Github:\nChatGPT 4o: %s\nChatGPT o1-preview: %s\nChatGPT o3-mini: %s\nLlama-3.1-405B: %s\nPhi-4: %s\nDeepSeek-R1: %s\n",
				c.Github.ArgsMap["4o"], c.Github.ArgsMap["o1p"], c.Github.ArgsMap["o3m"], c.Github.ArgsMap["llama"],
				c.Github.ArgsMap["phi4"], c.Github.ArgsMap["r1"])
		}
		send <- essentials.SendMsg(messageStruct, text, nil, false, false, "")
		return
	} else {
		return
	}

	if res == nil {
		return
	}
	if quoted != nil {
		sources := quoted.sources
		if !quoted.forwarded {
			sources = []*structs.MessageStruct{quoted.source}
		}
		c.sendChatResponseWithHistory(messageStruct, res, send, quoted.forwarded, sources...)
	} else {
		c.sendChatResponse(messageStruct, res, send)
	}
}

func (c *ChatAI) sendChatResponse(message *structs.MessageStruct, responses []string, send chan<- []byte, quoted ...*structs.MessageStruct) {
	c.sendChatResponseWithHistory(message, responses, send, false, quoted...)
}

func (c *ChatAI) sendChatResponseWithHistory(message *structs.MessageStruct, responses []string, send chan<- []byte, forceForward bool, quoted ...*structs.MessageStruct) {
	if len(responses) == 0 {
		return
	}
	texts := make([]string, len(responses))
	for i, response := range responses {
		texts[i] = response
		if c.panGu && !strings.HasPrefix(response, "base64://") {
			texts[i] = pangu.SpacingText(response)
		}
	}
	var segments []cqcode.ArrayMessage
	hasImages := false
	for _, text := range texts {
		if strings.HasPrefix(text, "base64://") {
			segments = append(segments, *cqcode.Image(text))
			hasImages = true
		} else {
			segments = append(segments, *cqcode.Text(text))
		}
	}
	if (message.MessageType == "group" && c.groupForward) || forceForward {
		botID, botName := essentials.Info.ForwardSender(message.SelfId)
		nodes := make([]structs.ForwardNode, 0, len(texts)+len(quoted)+1)
		for _, source := range append(quoted, message) {
			if source == nil {
				continue
			}
			content := chatForwardSourceContent(source.CleanMessage)
			if len(content) == 0 {
				continue
			}
			name := source.Sender.Card
			if name == "" {
				name = source.Sender.Nickname
			}
			uin := strconv.FormatInt(source.UserId, 10)
			if name == "" {
				name = uin
			}
			nodes = append(nodes, *essentials.ConstructForwardNode(uin, name, content))
		}
		for _, segment := range segments {
			nodes = append(nodes, *essentials.ConstructForwardNode(botID, botName, []cqcode.ArrayMessage{segment}))
		}
		echo := fmt.Sprintf("geminiforward|%d|%d", message.MessageId, chatActionSequence.Add(1))
		entry := essentials.EchoCache{
			Value:        structs.MessageStruct{SelfId: message.SelfId, MessageType: message.MessageType, GroupId: message.GroupId, UserId: message.UserId, MessageId: message.MessageId},
			Time:         time.Now().Unix(),
			FallbackText: strings.Join(texts, "\n\n"),
		}
		if c.historyTTL > 0 {
			entry.History = historySnapshot(nodes)
		}
		if hasImages {
			entry.FallbackMessage = segments
		}
		essentials.SetCache(echo, entry)
		if message.MessageType == "group" {
			send <- essentials.SendGroupForward(message, nodes, echo)
		} else {
			send <- essentials.SendPrivateForward(message, nodes, echo)
		}
		return
	}
	if len(segments) == 1 && segments[0].Type == "text" {
		send <- essentials.SendMsg(message, texts[0], nil, false, false, "")
	} else {
		send <- essentials.SendMsg(message, "", segments, false, false, "")
	}
}

func chatForwardSourceContent(message []cqcode.ArrayMessage) []cqcode.ArrayMessage {
	content := make([]cqcode.ArrayMessage, 0, len(message))
	for _, segment := range message {
		// The referenced message is included as its own node, so a reply segment
		// inside the forwarded prompt is redundant and can reference stale IDs.
		if segment.Type == "reply" || segment.Type == "forward" || segment.Type == "node" {
			continue
		}
		if _, isForward := chatForwardCard([]cqcode.ArrayMessage{segment}); isForward {
			continue
		}
		if segment.Type == "text" {
			text, ok := segment.Data["text"].(string)
			if !ok || strings.TrimSpace(text) == "" {
				continue
			}
		}
		data := make(map[string]any, len(segment.Data))
		for key, value := range segment.Data {
			data[key] = value
		}
		if segment.Type == "image" {
			if url, ok := data["url"].(string); ok && url != "" {
				if encoded := essentials.ImageToBase64(url); encoded != nil {
					data["file"] = *encoded
				} else {
					data["file"] = url
				}
			}
		}
		content = append(content, cqcode.ArrayMessage{Type: segment.Type, Data: data})
	}
	return content
}

func chatQuotedSource(echo *structs.EchoMessageStruct) *structs.MessageStruct {
	message := &structs.MessageStruct{UserId: echo.Data.Sender.UserId, CleanMessage: echo.Data.Message}
	message.Sender.Card = echo.Data.Sender.Card
	message.Sender.Nickname = echo.Data.Sender.Nickname
	if message.Sender.Nickname == "" {
		message.Sender.Nickname = echo.Data.Nickname
	}
	return message
}

func (c *ChatAI) receiveChatForwardEcho(echo *structs.EchoMessageStruct, send chan<- []byte) {
	failed := echo.Status == "failed" || (echo.Retcode != 0 && echo.Status != "async")
	if echo.Status == "unknown" {
		essentials.TakeCache(echo.Echo)
		return
	}
	if !failed && echo.Status != "ok" {
		return
	}
	entry, ok := essentials.TakeCache(echo.Echo)
	if ok && !failed && echo.Data.MessageId > 0 && len(entry.History) > 0 && entry.Value.SelfId > 0 {
		if err := essentials.SaveConversation(conversationRef(&entry.Value, echo.Data.MessageId), entry.History); err != nil {
			log.Printf("Save AI conversation: %v", err)
		}
	}
	if !ok || !failed {
		return
	}
	reason := echo.Message
	if reason == "" {
		reason = echo.Wording
	}
	log.Printf("ChatAI forward failed: group=%d message=%d retcode=%d reason=%s; replying with original answer", entry.Value.GroupId, entry.Value.MessageId, echo.Retcode, reason)
	if entry.FallbackMessage != nil {
		send <- essentials.SendMsg(&entry.Value, "", entry.FallbackMessage, false, true, "")
	} else {
		send <- essentials.SendMsg(&entry.Value, entry.FallbackText, nil, false, true, "")
	}
}

func (c *ChatAI) ReceiveEcho(echoMessageStruct *structs.EchoMessageStruct, send chan<- []byte) {
	if echoMessageStruct == nil {
		return
	}
	if strings.HasPrefix(echoMessageStruct.Echo, "chataireply|") {
		c.receiveChatReply(echoMessageStruct, send)
		return
	}
	if strings.HasPrefix(echoMessageStruct.Echo, "geminiforward|") {
		c.receiveChatForwardEcho(echoMessageStruct, send)
		return
	}
}
