package chatai

import (
	"MacArthurGo/structs/cqcode"
	"regexp"
	"strings"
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
	Content []cqcode.ArrayMessage
}

type TextMessage struct {
	Role    Role   `json:"role"`
	Content string `json:"content"`
}

var answerHeading = regexp.MustCompile(`(?i)^\s*\[gemini-[^\]\r\n]+\]\s*\[(?:minimal|low|mid|medium|high|xhigh)\]\s*answer:\s*`)
var legacyAnswerHeading = regexp.MustCompile(`(?i)^\s*(?:gemini-[\w./:-]+|gpt-[\w./:-]+|chatgpt-[\w./:-]+|o[134](?:-[\w./:-]+)?|qwen[\w./:-]*|qwq[\w./:-]*|deepseek[\w./:-]*|meta-llama[\w./:-]*|phi[\w./:-]*)\s*(?:response:|:\s)\s*`)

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
		data := make(map[string]any, len(segment.Data))
		for key, value := range segment.Data {
			data[key] = value
		}
		if segment.Type == "text" {
			text, ok := data["text"].(string)
			if !ok {
				continue
			}
			if leading && result.Role == RoleAssistant {
				cleaned := answerHeading.ReplaceAllString(text, "")
				if cleaned == text {
					cleaned = legacyAnswerHeading.ReplaceAllString(text, "")
				}
				text = cleaned
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			data["text"] = text
		}
		leading = false
		result.Content = append(result.Content, cqcode.ArrayMessage{Type: segment.Type, Data: data})
	}
	return result
}

func Conversation(history []Turn, current []cqcode.ArrayMessage) []Turn {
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
				value, _ := segment.Data["text"].(string)
				text.WriteString(value)
			}
		}
		if text.Len() > 0 {
			messages = append(messages, TextMessage{Role: turn.Role, Content: text.String()})
		}
	}
	return messages
}
