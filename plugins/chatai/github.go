package chatai

import (
	"MacArthurGo/plugins/essentials"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

type Github struct {
	Enabled bool
	ArgsMap map[string]string
	Token   string
}

var thinkPattern = regexp.MustCompile(`<think>([\s\S]*?)</think>`)

type Results struct {
	Choices []struct {
		ContentFilterResults struct {
			Hate struct {
				Filtered bool   `json:"filtered"`
				Severity string `json:"severity"`
			} `json:"hate"`
			ProtectedMaterialCode struct {
				Filtered bool `json:"filtered"`
				Detected bool `json:"detected"`
			} `json:"protected_material_code"`
			ProtectedMaterialText struct {
				Filtered bool `json:"filtered"`
				Detected bool `json:"detected"`
			} `json:"protected_material_text"`
			SelfHarm struct {
				Filtered bool   `json:"filtered"`
				Severity string `json:"severity"`
			} `json:"self_harm"`
			Sexual struct {
				Filtered bool   `json:"filtered"`
				Severity string `json:"severity"`
			} `json:"sexual"`
			Violence struct {
				Filtered bool   `json:"filtered"`
				Severity string `json:"severity"`
			} `json:"violence"`
		} `json:"content_filter_results"`
		FinishReason string `json:"finish_reason"`
		Index        int    `json:"index"`
		Message      struct {
			Content string `json:"content"`
			Role    string `json:"role"`
		} `json:"message"`
	} `json:"choices"`
	Created             int    `json:"created"`
	ID                  string `json:"id"`
	Model               string `json:"model"`
	Object              string `json:"object"`
	PromptFilterResults []struct {
		PromptIndex          int `json:"prompt_index"`
		ContentFilterResults struct {
			Hate struct {
				Filtered bool   `json:"filtered"`
				Severity string `json:"severity"`
			} `json:"hate"`
			Jailbreak struct {
				Filtered bool `json:"filtered"`
				Detected bool `json:"detected"`
			} `json:"jailbreak"`
			SelfHarm struct {
				Filtered bool   `json:"filtered"`
				Severity string `json:"severity"`
			} `json:"self_harm"`
			Sexual struct {
				Filtered bool   `json:"filtered"`
				Severity string `json:"severity"`
			} `json:"sexual"`
			Violence struct {
				Filtered bool   `json:"filtered"`
				Severity string `json:"severity"`
			} `json:"violence"`
		} `json:"content_filter_results"`
	} `json:"prompt_filter_results"`
	SystemFingerprint string `json:"system_fingerprint"`
	Usage             struct {
		CompletionTokens        int `json:"completion_tokens"`
		CompletionTokensDetails struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		PromptTokens        int `json:"prompt_tokens"`
		PromptTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		TotalTokens int `json:"total_tokens"`
	} `json:"usage"`
}

func (c *Github) RequireAnswer(str string, model string) []string {
	return c.RequireConversation([]TextMessage{{Role: RoleUser, Content: str}}, model)
}

func (c *Github) RequireConversation(conversation []TextMessage, model string) []string {
	const api = "https://models.inference.ai.azure.com/chat/completions"

	var res []string

	payload, err := json.Marshal(struct {
		Messages []TextMessage `json:"messages"`
		Model    string        `json:"model"`
	}{
		Messages: conversation,
		Model:    model,
	})
	if err != nil {
		return []string{fmt.Sprintf("Marshal request error: %v", err)}
	}

	req, err := http.NewRequest(http.MethodPost, api, bytes.NewReader(payload))
	if err != nil {
		res = append(res, fmt.Sprintf("NewRequest error: %v", err))
		return res
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)

	resp, err := essentials.HTTPClient.Do(req)
	if err != nil {
		res = append(res, fmt.Sprintf("Do error: %v", err))
		return res
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res = append(res, fmt.Sprintf("GitHub Models response error: %s", resp.Status))
		resp.Body.Close()
		return res
	}

	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			res = append(res, fmt.Sprintf("Body close error: %v", err))
		}
	}(resp.Body)

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		res = append(res, fmt.Sprintf("Read body error: %v", err))
		return res
	}

	var result Results
	if err := json.Unmarshal(body, &result); err != nil {
		res = append(res, fmt.Sprintf("Unmarshal error: %v", err))
		return res
	}

	if len(result.Choices) == 0 {
		res = append(res, "No choices found")
		res = append(res, "抵达 Rate Limit, 请稍后再试或更换模型")
		return res
	}

	firstChoice := result.Choices[0]
	message := firstChoice.Message

	if message.Content == "" {
		res = append(res, "Content field not found")
		return res
	}

	res = append(res, fmt.Sprintf("%s response:", model))
	thinking, content := splitThinkContent(message.Content)
	if thinking != "" {
		res = append(res, thinking)
	}
	res = append(res, content)

	return res
}

func splitThinkContent(content string) (string, string) {
	matches := thinkPattern.FindStringSubmatch(content)

	if len(matches) < 2 {
		return "", content
	}

	thinkPart := strings.TrimSpace(matches[1])
	contentPart := strings.Replace(content, matches[0], "", 1)
	contentPart = strings.TrimSpace(contentPart)

	return thinkPart, contentPart
}
