package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/vinta/pangu"
)

type ChatAI struct {
	historyTTL   time.Duration
	ChatGPT      *chatai.ChatGPT
	QWen         *chatai.QWen
	Gemini       *chatai.Gemini
	Grok         chatai.Grok
	Github       *chatai.Github
	FullArgs     []string
	groupForward bool
	panGu        bool
	limits       chatRateLimits
}

func registerChatAI() error {
	plugin, err := newChatAIPlugin()
	if err != nil {
		return err
	}
	return essentials.Register(plugin)
}

func newChatAIPlugin() (*essentials.Plugin, error) {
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
	grokConfig := base.Config.Plugins.ChatAI.Grok
	grok := chatai.Grok{
		Enabled:         grokConfig.Enable && strings.TrimSpace(grokConfig.APIKey) != "",
		Args:            grokConfig.Args,
		APIKey:          strings.TrimSpace(grokConfig.APIKey),
		ReasoningEffort: grokConfig.ReasoningEffort,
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
			if v != "" {
				fullArgs = append(fullArgs, v)
			}
		}
	}
	if grok.Enabled {
		fullArgs = append(fullArgs, grok.Args...)
	}
	if github.Enabled {
		for _, v := range github.ArgsMap {
			if v != "" {
				fullArgs = append(fullArgs, v)
			}
		}
	}

	ttl := time.Duration(base.Config.Plugins.ChatAI.HistoryHours) * time.Hour
	if base.Config.Plugins.ChatAI.Enable && ttl > 0 {
		if err := essentials.InitConversations(); err != nil {
			return nil, err
		}
	}
	chatAI := ChatAI{
		limits: chatRateLimits{
			userRPM:  base.Config.Plugins.ChatAI.UserRPM,
			groupRPM: base.Config.Plugins.ChatAI.GroupRPM,
		},
		historyTTL:   ttl,
		ChatGPT:      &chatGPT,
		QWen:         &qWen,
		Gemini:       &gemini,
		Grok:         grok,
		Github:       &github,
		FullArgs:     fullArgs,
		groupForward: base.Config.Plugins.ChatAI.GroupForward,
		panGu:        base.Config.Plugins.ChatAI.PanGu,
	}
	plugin := &essentials.Plugin{
		CommandsOnly: true,
		Name:         "chatAI",
		Enabled:      base.Config.Plugins.ChatAI.Enable,
		Args:         append(fullArgs, "/chatai"),
		Handler:      &chatAI,
	}

	return plugin, nil
}

func (c *ChatAI) ReceiveMessage(m *bot.Message, send bot.Session) {
	if job := c.PrepareMessage(m, send, false); job != nil {
		job()
	}
}

func (c *ChatAI) PrepareMessage(messageStruct *bot.Message, send bot.Session, full bool) func() {
	if messageStruct == nil || send.Ctx.Err() != nil {
		return nil
	}
	if messageStruct.Command == "/chatai" {
		manageChatAccess(messageStruct, send)
		return nil
	}
	if !essentials.CheckArgumentArray(messageStruct.Command, c.FullArgs) {
		return nil
	}

	if len(messageStruct.Args) < 1 {
		return nil
	}
	var help string
	if messageStruct.Command == "/aihelp" || messageStruct.Command == "/ai帮助" {
		help = c.chatHelp(messageStruct)
		if help == "" {
			return nil
		}
	} else if !c.chatAccessAllowed(messageStruct) {
		return nil
	}
	// Reject overload before charging either RPM bucket.
	if help == "" && full {
		send.Reply(messageStruct, bot.Text("AI 任务已满，请稍后重试。"))
		return nil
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
		send.Reply(messageStruct, bot.Text(text))
		return nil
	}
	if help != "" {
		send.Send(messageStruct, bot.Text(help))
		return nil
	}
	return func() { c.runQuestion(messageStruct, send) }
}

func (c *ChatAI) runQuestion(messageStruct *bot.Message, send bot.Session) {
	if send.Ctx.Err() != nil {
		return
	}
	if messageStruct.Scene == bot.Group && messageStruct.Seq > 0 {
		ctx, cancel := context.WithTimeout(send.Ctx, 2*time.Second)
		err := send.API.React(ctx, messageStruct.GroupID, messageStruct.Seq, '👀')
		cancel()
		if send.Ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("ChatAI reaction failed: %v", err)
		}
	}
	if c.beginChatReply(messageStruct, send) {
		return
	}
	c.answerMessage(messageStruct, nil, send)
}

func (c *ChatAI) chatHelp(m *bot.Message) string {
	var text string
	if c.ChatGPT != nil && c.ChatGPT.Enabled && chatProviderAllowed(m, "chatgpt") {
		text += fmt.Sprintf("ChatGPT:\n%s: %s\n\n", c.ChatGPT.Model, c.ChatGPT.Args)
	}
	if c.QWen != nil && c.QWen.Enabled && chatProviderAllowed(m, "qwen") {
		text += fmt.Sprintf("QWen:\n%s: %s\n\n", c.QWen.Model, c.QWen.Args)
	}
	if c.Gemini != nil && c.Gemini.Enabled && chatProviderAllowed(m, "gemini") {
		text += fmt.Sprintf("Gemini:\n%s: %s\n%s: %s\n%s: %s\nThinking: %s %s 后可选 low、mid/medium、high，默认 medium\n\n",
			chatai.GeminiFlashModel, c.Gemini.ArgsMap["flash"], chatai.GeminiImageModel, c.Gemini.ArgsMap["image"], chatai.GeminiProModel, c.Gemini.ArgsMap["pro"], c.Gemini.ArgsMap["pro"], c.Gemini.ArgsMap["flash"])
	}
	if c.Grok.Enabled && chatProviderAllowed(m, "grok") {
		text += fmt.Sprintf("Grok:\n%s: %s\n推理等级可选 low、medium、high、xhigh，默认 %s。\n\n",
			chatai.GrokModel, strings.Join(c.Grok.Args, "、"), c.Grok.ReasoningEffort)
	}
	if c.Github != nil && c.Github.Enabled && chatProviderAllowed(m, "github") {
		text += fmt.Sprintf("Github:\nChatGPT 4o: %s\nChatGPT o1-preview: %s\nChatGPT o3-mini: %s\nLlama-3.1-405B: %s\nPhi-4: %s\nDeepSeek-R1: %s\n",
			c.Github.ArgsMap["4o"], c.Github.ArgsMap["o1p"], c.Github.ArgsMap["o3m"], c.Github.ArgsMap["llama"],
			c.Github.ArgsMap["phi4"], c.Github.ArgsMap["r1"])
	}
	return text
}

func (c *ChatAI) answerMessage(messageStruct *bot.Message, quoted *chatQuote, send bot.Session) {
	message := messageStruct.Args
	var history []chatai.Turn
	if quoted != nil {
		history = quoted.turns
	}
	conversation := chatai.TextMessages(chatai.Conversation(history, message))

	ctx, cancel := context.WithTimeout(send.Ctx, 3*time.Minute)
	defer cancel()
	var res []string
	var modelErr error
	provider, key := c.chatRoute(messageStruct.Command)
	switch provider {
	case "chatgpt":
		res = c.ChatGPT.RequireConversation(ctx, conversation)
	case "qwen":
		res = c.QWen.RequireConversation(ctx, conversation)
	case "gemini":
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
		res, modelErr = c.Gemini.RequireConversation(ctx, message, history, model)
	case "grok":
		prompt, effort := c.Grok.ParsePrompt(message)
		turns := chatai.Conversation(history, prompt)
		if len(turns) == 1 && len(turns[0].Content) == 0 {
			send.Reply(messageStruct, bot.Text("请在指令后输入问题或附上图片。"))
			return
		}
		res, modelErr = c.Grok.RequireConversation(ctx, turns, effort)
		// Keep the effort selector out of the saved user turn on follow-ups.
		cleaned := *messageStruct
		cleaned.Args = prompt
		messageStruct = &cleaned
	case "github":
		switch key {
		case "4o":
			res = c.Github.RequireConversation(ctx, conversation, "gpt-4o")
		case "o1p":
			res = c.Github.RequireConversation(ctx, conversation, "o1-preview")
		case "o3m":
			res = c.Github.RequireConversation(ctx, conversation, "o3-mini")
		case "llama":
			res = c.Github.RequireConversation(ctx, conversation, "Meta-Llama-3.1-405B-Instruct")
		case "phi4":
			res = c.Github.RequireConversation(ctx, conversation, "Phi-4")
		case "r1":
			res = c.Github.RequireConversation(ctx, conversation, "DeepSeek-R1")
		default:
			return
		}
	default:
		return
	}

	if send.Ctx.Err() != nil {
		return
	}
	if ctx.Err() == context.DeadlineExceeded {
		send.Reply(messageStruct, bot.Text("AI 请求超时，请稍后重试"))
		return
	}
	if errors.Is(modelErr, chatai.ErrChatImageLimit) {
		send.Reply(messageStruct, bot.Text(chatai.ErrChatImageLimit.Error()))
		return
	}
	if errors.Is(modelErr, chatai.ErrChatImage) {
		send.Reply(messageStruct, bot.Text("图片读取失败，请重新发送图片后再试。"))
		return
	}
	if res == nil {
		if modelErr != nil {
			send.Reply(messageStruct, bot.Text("AI 请求失败，请稍后重试。"))
		}
		return
	}
	if quoted != nil {
		c.sendChatResponseWithHistory(messageStruct, res, send, quoted.forwarded, quoted.sources...)
	} else {
		c.sendChatResponse(messageStruct, res, send)
	}
}

func (c *ChatAI) sendChatResponse(message *bot.Message, responses []string, send bot.Session, quoted ...*bot.Message) {
	c.sendChatResponseWithHistory(message, responses, send, false, quoted...)
}

func (c *ChatAI) sendChatResponseWithHistory(message *bot.Message, responses []string, send bot.Session, forceForward bool, quoted ...*bot.Message) {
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
	var segments []bot.Segment
	hasImages := false
	for _, text := range texts {
		if strings.HasPrefix(text, "base64://") {
			segments = append(segments, bot.Image(text))
			hasImages = true
		} else {
			segments = append(segments, bot.Text(text))
		}
	}
	if (message.Scene == "group" && c.groupForward) || forceForward {
		botID, botName := essentials.Info.ForwardSender(message.SelfID)
		nodes := make([]bot.Node, 0, len(texts)+len(quoted)+1)
		for _, source := range append(quoted, message) {
			if source == nil {
				continue
			}
			content := chatForwardSourceContent(source.Args)
			if len(content) == 0 {
				continue
			}
			name := source.Sender.Card
			if name == "" {
				name = source.Sender.Nickname
			}
			uin := strconv.FormatInt(source.UserID, 10)
			if name == "" {
				name = uin
			}
			nodes = append(nodes, bot.Node{SourceSeq: source.Seq, UserID: source.UserID, Name: name, Segments: content})
		}
		for _, segment := range segments {
			nodes = append(nodes, bot.Node{UserID: botID, Name: botName, Segments: []bot.Segment{segment}})
		}
		receipt, err := send.Forward(message, nodes)
		if err != nil {
			var rejected *bot.Rejection
			if errors.As(err, &rejected) {
				if !hasImages {
					segments = []bot.Segment{bot.Text(strings.Join(texts, "\n\n"))}
				}
				send.Reply(message, segments...)
			}
			return
		}
		if c.historyTTL > 0 && receipt.Seq > 0 && message.SelfID > 0 {
			if snapshot := historySnapshot(nodes); len(snapshot) > 0 {
				if err := essentials.SaveConversation(conversationRef(message, receipt.Seq), snapshot); err != nil {
					log.Printf("Save AI conversation: %v", err)
				}
			}
		}
		return
	}
	send.Send(message, segments...)
}

func chatForwardSourceContent(message []bot.Segment) []bot.Segment {
	content := make([]bot.Segment, 0, len(message))
	for _, s := range message {
		switch s.Type {
		case bot.TextKind:
			if strings.TrimSpace(s.Text) == "" {
				continue
			}
		case bot.ImageKind, bot.AudioKind, bot.VideoKind, bot.FaceKind, bot.MentionKind, bot.MentionAllKind:
		default:
			continue
		}
		content = append(content, s)
	}
	return content
}
