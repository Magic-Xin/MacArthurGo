package chatai

import (
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"google.golang.org/genai"
)

const (
	GeminiFlashModel = "gemini-4-helium"
	GeminiProModel   = "gemini-4-neon"
	GeminiImageModel = "gemini-3-pro-image-preview"
)

var geminiThinkingArgument = regexp.MustCompile(`(?i)^\s*(minimal|low|medium|high|xhigh)(?:\s+|$)`)

type Gemini struct {
	Enabled              bool
	ArgsMap              map[string]string
	FlashReasoningEffort string
	ProReasoningEffort   string
	ApiKey               string
	httpOptions          genai.HTTPOptions
}

func (g *Gemini) RequireConversation(ctx context.Context, originMessage []bot.Segment, history []Turn, modelName string) ([]string, error) {
	prompt, level := ParseGeminiThinking(originMessage, modelName)
	return g.GenerateConversation(ctx, Conversation(history, prompt), modelName, level)
}

// GenerateConversation uses already parsed turns so a second leading word
// such as "high" in "low high school" remains part of the question.
func (g *Gemini) GenerateConversation(ctx context.Context, turns []Turn, modelName string, thinkingLevel genai.ThinkingLevel) ([]string, error) {
	var contents []*genai.Content
	images, err := newImageBudget(turns)
	if err != nil {
		return nil, err
	}
	for _, turn := range turns {
		var parts []*genai.Part
		for _, msg := range turn.Content {
			switch msg.Type {
			case bot.ImageKind:
				data, imgType, err := images.fetch(ctx, msg.URI)
				if err != nil {
					return nil, err
				}
				parts = append(parts, &genai.Part{InlineData: &genai.Blob{Data: data, MIMEType: imgType}})
			case bot.TextKind:
				if text := msg.Text; text != "" {
					parts = append(parts, &genai.Part{Text: text})
				}
			}
		}
		if len(parts) == 0 {
			continue
		}
		role := genai.RoleUser
		if turn.Role == RoleAssistant {
			role = genai.RoleModel
		}
		contents = append(contents, &genai.Content{Role: role, Parts: parts})
	}

	return g.getConversationResponse(ctx, contents, modelName, thinkingLevel)
}

func (g *Gemini) GetResponse(ctx context.Context, parts []*genai.Part, modelName string, thinkingLevel genai.ThinkingLevel) ([]string, error) {
	return g.getConversationResponse(ctx, []*genai.Content{{Role: genai.RoleUser, Parts: parts}}, modelName, thinkingLevel)
}

func (g *Gemini) getConversationResponse(ctx context.Context, contents []*genai.Content, modelName string, thinkingLevel genai.ThinkingLevel) ([]string, error) {
	effectiveLevel := g.effectiveThinkingLevel(modelName, thinkingLevel)
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:      g.ApiKey,
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: g.httpOptions,
	})
	if err != nil {
		log.Printf("Gemini client error: %v", err)
		return geminiErrorResponse(modelName, effectiveLevel, fmt.Sprintf("Gemini client error: %v", err)), err
	}

	config := &genai.GenerateContentConfig{
		SafetySettings: geminiSafetySettings(),
	}

	config.ThinkingConfig = geminiThinkingConfig(modelName, effectiveLevel)
	config.Tools = geminiTools(modelName)

	if strings.Contains(modelName, "image") {
		config.ResponseModalities = []string{"TEXT", "IMAGE"}
	}

	started := time.Now()
	resp, err := client.Models.GenerateContent(ctx, modelName, contents, config)
	elapsed := time.Since(started)
	if err != nil {
		log.Printf("Gemini generate error: %v", err)
		return geminiErrorResponse(modelName, effectiveLevel, fmt.Sprintf("Gemini generate error: %v", err)), err
	}

	responses := formatGeminiResponse(resp, modelName, effectiveLevel)
	responses[0] = ThinkingTime(elapsed) + "\n" + responses[0]
	return responses, nil
}

func (g *Gemini) CompleteText(ctx context.Context, modelName string, thinkingLevel genai.ThinkingLevel, prompt string) (string, time.Duration, error) {
	if !IsGeminiTextModel(modelName) {
		return "", 0, fmt.Errorf("unsupported Gemini text model %q", modelName)
	}
	if strings.TrimSpace(g.ApiKey) == "" {
		return "", 0, errors.New("Gemini API key is empty")
	}
	effectiveLevel := g.effectiveThinkingLevel(modelName, thinkingLevel)
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:      g.ApiKey,
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: g.httpOptions,
	})
	if err != nil {
		return "", 0, err
	}
	config := &genai.GenerateContentConfig{
		SafetySettings: geminiSafetySettings(),
		ThinkingConfig: geminiThinkingConfig(modelName, effectiveLevel),
	}
	contents := []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{{Text: prompt}}}}
	started := time.Now()
	resp, err := client.Models.GenerateContent(ctx, modelName, contents, config)
	elapsed := time.Since(started)
	if err != nil {
		return "", elapsed, err
	}
	text := extractGeminiAnswerText(resp)
	if text == "" {
		return "", elapsed, errors.New("Gemini returned no text")
	}
	return text, elapsed, nil
}

func geminiSafetySettings() []*genai.SafetySetting {
	return []*genai.SafetySetting{
		{
			Category:  genai.HarmCategoryHateSpeech,
			Threshold: genai.HarmBlockThresholdBlockNone,
		},
		{
			Category:  genai.HarmCategoryDangerousContent,
			Threshold: genai.HarmBlockThresholdBlockNone,
		},
		{
			Category:  genai.HarmCategoryHarassment,
			Threshold: genai.HarmBlockThresholdBlockNone,
		},
		{
			Category:  genai.HarmCategorySexuallyExplicit,
			Threshold: genai.HarmBlockThresholdBlockNone,
		},
	}
}

func extractGeminiAnswerText(resp *genai.GenerateContentResponse) string {
	if resp == nil {
		return ""
	}
	var answer strings.Builder
	for _, c := range resp.Candidates {
		if c == nil || c.Content == nil {
			continue
		}
		for _, part := range c.Content.Parts {
			if part == nil || part.Thought {
				continue
			}
			if part.Text != "" {
				answer.WriteString(part.Text)
			}
		}
		break
	}
	return strings.TrimSpace(answer.String())
}

func ParseGeminiThinkingLevel(value, modelName string) (genai.ThinkingLevel, bool) {
	return parseGeminiThinkingLevel(value, modelName)
}

func IsGeminiTextModel(modelName string) bool {
	return modelName == GeminiFlashModel || modelName == GeminiProModel
}

func parseGeminiThinkingLevel(value, modelName string) (genai.ThinkingLevel, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "minimal":
		if modelName == GeminiFlashModel {
			return genai.ThinkingLevelMinimal, true
		}
		return "", false
	case "low":
		return genai.ThinkingLevelLow, true
	case "medium":
		return genai.ThinkingLevelMedium, true
	case "high":
		return genai.ThinkingLevelHigh, true
	case "xhigh":
		return genai.ThinkingLevelXhigh, true
	default:
		return "", false
	}
}

func (g *Gemini) DefaultThinkingLevel(modelName string) genai.ThinkingLevel {
	if !IsGeminiTextModel(modelName) {
		return ""
	}
	var configured string
	if g != nil {
		switch modelName {
		case GeminiFlashModel:
			configured = g.FlashReasoningEffort
		case GeminiProModel:
			configured = g.ProReasoningEffort
		}
	}
	if level, ok := parseGeminiThinkingLevel(configured, modelName); ok {
		return level
	}
	return genai.ThinkingLevelMedium
}

func (g *Gemini) effectiveThinkingLevel(modelName string, requested genai.ThinkingLevel) genai.ThinkingLevel {
	if !IsGeminiTextModel(modelName) {
		return ""
	}
	if requested != "" {
		return requested
	}
	return g.DefaultThinkingLevel(modelName)
}

// ParseGeminiThinking consumes only a leading selector supported by the model.
func ParseGeminiThinking(message []bot.Segment, modelName string) ([]bot.Segment, genai.ThinkingLevel) {
	if !IsGeminiTextModel(modelName) {
		return message, ""
	}
	cleaned, level := parseEffort(message, geminiThinkingArgument)
	if level == "minimal" && modelName != GeminiFlashModel {
		return message, ""
	}
	return cleaned, genai.ThinkingLevel(strings.ToUpper(level))
}

func geminiThinkingConfig(modelName string, requested genai.ThinkingLevel) *genai.ThinkingConfig {
	if !IsGeminiTextModel(modelName) {
		return nil
	}
	// Keep reasoning enabled without requesting a thought summary.
	return &genai.ThinkingConfig{ThinkingLevel: effectiveGeminiThinkingLevel(requested)}
}

func effectiveGeminiThinkingLevel(requested genai.ThinkingLevel) genai.ThinkingLevel {
	if requested == "" {
		return genai.ThinkingLevelMedium
	}
	return requested
}

func geminiTextResponse(modelName string, thinkingLevel genai.ThinkingLevel, answer string) []string {
	level := strings.ToLower(string(effectiveGeminiThinkingLevel(thinkingLevel)))
	prefix := fmt.Sprintf("[%s] [%s]", modelName, level)
	return []string{prefix + " answer:\n" + answer}
}

func geminiErrorResponse(modelName string, thinkingLevel genai.ThinkingLevel, message string) []string {
	if IsGeminiTextModel(modelName) {
		return geminiTextResponse(modelName, thinkingLevel, message)
	}
	return []string{message}
}

func formatGeminiResponse(resp *genai.GenerateContentResponse, modelName string, thinkingLevel genai.ThinkingLevel) []string {
	var answer strings.Builder
	var images []string

	if resp != nil {
		for _, c := range resp.Candidates {
			if c == nil || c.Content == nil {
				continue
			}
			for _, part := range c.Content.Parts {
				if part == nil {
					continue
				}
				if part.Thought {
					continue
				}
				if part.Text != "" {
					answer.WriteString(part.Text)
				}
				if part.InlineData != nil {
					img := base64.StdEncoding.EncodeToString(part.InlineData.Data)
					images = append(images, "base64://"+img)
				}
			}
			// Candidates are alternatives, not consecutive pieces of one answer.
			break
		}
	}

	answerText := strings.TrimSpace(essentials.RemoveMarkdown(answer.String()))
	if !IsGeminiTextModel(modelName) {
		res := []string{modelName + " response: "}
		if answerText != "" {
			res = append(res, answerText)
		}
		return append(res, images...)
	}
	if answerText == "" {
		answerText = "模型未返回回答"
	}
	return geminiTextResponse(modelName, thinkingLevel, answerText)
}

func geminiTools(modelName string) []*genai.Tool {
	if strings.Contains(modelName, "image") {
		return nil
	}
	return []*genai.Tool{
		{GoogleSearch: &genai.GoogleSearch{}},
	}
}
