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
	"google.golang.org/genai"
)

const geminiHighDemandMessage = "当前模型由于高负载暂时不可用，请稍后再试或更换模型。"

func geminiHighDemand(err error) bool {
	var apiErr genai.APIError
	return errors.As(err, &apiErr) && strings.Contains(strings.ToLower(apiErr.Message), "this model is currently experiencing high demand")
}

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
	geminiConfig := base.Config.Plugins.ChatAI.Gemini
	gemini := chatai.Gemini{
		Enabled: geminiConfig.Enable,
		ArgsMap: map[string]string{
			"flash": geminiConfig.ArgsMap["flash"],
			"pro":   geminiConfig.ArgsMap["pro"],
			"image": geminiConfig.ArgsMap["image"],
		},
		FlashReasoningEffort: geminiConfig.ReasoningEffort.Flash,
		ProReasoningEffort:   geminiConfig.ReasoningEffort.Pro,
		ApiKey:               geminiConfig.APIKey,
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
	send.Acknowledge(messageStruct)
	if send.Ctx.Err() != nil {
		return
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
		flashDefault := strings.ToLower(string(c.Gemini.DefaultThinkingLevel(chatai.GeminiFlashModel)))
		proDefault := strings.ToLower(string(c.Gemini.DefaultThinkingLevel(chatai.GeminiProModel)))
		text += fmt.Sprintf("Gemini:\n%s: %s 可选 %s\n%s: %s 可选 %s\n%s: %s\n\n",
			chatai.GeminiFlashModel, c.Gemini.ArgsMap["flash"], formatEffortOptions([]string{"minimal", "low", "medium", "high", "xhigh"}, flashDefault),
			chatai.GeminiProModel, c.Gemini.ArgsMap["pro"], formatEffortOptions([]string{"low", "medium", "high", "xhigh"}, proDefault),
			chatai.GeminiImageModel, c.Gemini.ArgsMap["image"])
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
	prompt := messageStruct.Args
	var history []chatai.Turn
	if quoted != nil {
		history = quoted.turns
	}
	provider, key := c.chatRoute(messageStruct.Command)
	var conversation []chatai.TextMessage
	if provider != "gemini" && provider != "grok" {
		conversation = chatai.TextMessages(chatai.Conversation(history, prompt))
	}

	ctx, cancel := context.WithTimeout(send.Ctx, 3*time.Minute)
	defer cancel()
	var res []string
	var modelErr error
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
		cleaned, level := chatai.ParseGeminiThinking(prompt, model)
		prompt = cleaned
		turns := chatai.Conversation(history, prompt)
		if len(turns) == 1 && len(turns[0].Content) == 0 {
			send.Reply(messageStruct, bot.Text("请在指令后输入问题或附上图片。"))
			return
		}
		res, modelErr = c.Gemini.GenerateConversation(ctx, turns, model, level)
	case "grok":
		var effort string
		prompt, effort = c.Grok.ParsePrompt(prompt)
		turns := chatai.Conversation(history, prompt)
		if len(turns) == 1 && len(turns[0].Content) == 0 {
			send.Reply(messageStruct, bot.Text("请在指令后输入问题或附上图片。"))
			return
		}
		res, modelErr = c.Grok.RequireConversation(ctx, turns, effort)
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
	// Service notices must not become assistant turns in forwarded history.
	if provider == "gemini" && geminiHighDemand(modelErr) {
		send.Reply(messageStruct, bot.Text(geminiHighDemandMessage))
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
	// Forward and persist exactly the prompt used for this request. The original
	// message is shared with other plugins and must remain unchanged.
	origin := *messageStruct
	origin.Args = prompt
	if quoted != nil {
		c.sendChatResponseWithHistory(&origin, res, send, quoted.forwarded, quoted.sources...)
	} else {
		c.sendChatResponse(&origin, res, send)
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

func formatEffortOptions(levels []string, defaultLevel string) string {
	formatted := make([]string, len(levels))
	for i, level := range levels {
		if level == defaultLevel {
			formatted[i] = level + "(默认)"
		} else {
			formatted[i] = level
		}
	}
	return strings.Join(formatted, "、")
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
