package chatai

import (
	"MacArthurGo/internal/bot"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Turn keeps the speaker separate from message content throughout quote parsing
// and provider serialization. Display names and answer headings never set roles.
type Turn struct {
	Role    Role
	Content []bot.Segment
}

type TextMessage struct {
	Role    Role   `json:"role"`
	Content string `json:"content"`
}

// ThinkingTime reports the API round trip, including network and provider latency.
func ThinkingTime(elapsed time.Duration) string {
	return fmt.Sprintf("(已深度思考 %.1f 秒)", elapsed.Seconds())
}

var timingHeading = regexp.MustCompile(`^\s*\(已深度思考 [0-9]+\.[0-9] 秒\)(?:\r?\n|$)`)
var answerHeading = regexp.MustCompile(`(?i)^\s*\[(?:gemini|grok)-[^\]\r\n]+\]\s*\[(?:minimal|low|mid|medium|high|xhigh)\]\s*answer:\s*`)
var legacyAnswerHeading = regexp.MustCompile(`(?i)^\s*(?:gemini-[\w./:-]+|gpt-[\w./:-]+|chatgpt-[\w./:-]+|o[134](?:-[\w./:-]+)?|qwen[\w./:-]*|qwq[\w./:-]*|deepseek[\w./:-]*|meta-llama[\w./:-]*|phi[\w./:-]*)\s*(?:response:|:\s)\s*`)

// Only a separate leading word in the current prompt selects an effort.
// Preserve the original message shared by all plugins.
func parseEffort(message []bot.Segment, pattern *regexp.Regexp) ([]bot.Segment, string) {
	for i, part := range message {
		if part.Type != bot.TextKind || strings.TrimSpace(part.Text) == "" {
			continue
		}
		match := pattern.FindStringSubmatch(part.Text)
		if match == nil {
			break
		}
		cleaned := append([]bot.Segment(nil), message...)
		cleaned[i].Text = part.Text[len(match[0]):]
		return cleaned, strings.ToLower(match[1])
	}
	return message, ""
}

// PrepareTurn copies segments before removing bot-generated headings. Only a
// leading heading in an assistant turn is removed; user text and answer bodies
// (including quoted examples of headings) remain intact.
func PrepareTurn(turn Turn) Turn {
	result := Turn{Role: turn.Role}
	if result.Role != RoleAssistant {
		result.Role = RoleUser
	}
	leading := true
	for _, segment := range turn.Content {
		if segment.Type != "text" && segment.Type != "image" {
			continue
		}
		if segment.Type == "text" {
			text := segment.Text
			if leading && result.Role == RoleAssistant {
				text = timingHeading.ReplaceAllString(text, "")
				cleaned := answerHeading.ReplaceAllString(text, "")
				if cleaned == text {
					cleaned = legacyAnswerHeading.ReplaceAllString(text, "")
				}
				text = cleaned
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			segment.Text = text
		}
		leading = false
		result.Content = append(result.Content, segment)
	}
	return result
}

func Conversation(history []Turn, current []bot.Segment) []Turn {
	turns := make([]Turn, 0, len(history)+1)
	for _, turn := range history {
		turn = PrepareTurn(turn)
		if len(turn.Content) > 0 {
			turns = append(turns, turn)
		}
	}
	return append(turns, PrepareTurn(Turn{Role: RoleUser, Content: current}))
}

func TextMessages(turns []Turn) []TextMessage {
	messages := make([]TextMessage, 0, len(turns))
	for _, turn := range turns {
		var text strings.Builder
		for _, segment := range turn.Content {
			if segment.Type == "text" {
				value := segment.Text
				text.WriteString(value)
			}
		}
		if text.Len() > 0 {
			messages = append(messages, TextMessage{Role: turn.Role, Content: text.String()})
		}
	}
	return messages
}
