package chatai

import (
	"MacArthurGo/plugins/essentials"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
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

func (c *Github) RequireConversation(ctx context.Context, conversation []TextMessage, model string) []string {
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

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api, bytes.NewReader(payload))
	if err != nil {
		res = append(res, fmt.Sprintf("NewRequest error: %v", err))
		return res
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)

	started := time.Now()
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

	var result Results
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&result); err != nil {
		return []string{"GitHub Models 响应无效或过大。"}
	}
	elapsed := time.Since(started)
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

	res = append(res, ThinkingTime(elapsed)+"\n"+model+" response:")
	thinking, content := splitThinkContent(message.Content)
	if thinking != "" {
		res = append(res, thinking)
	}
	res = append(res, content)

	return res
}

func (c *Github) CompleteText(ctx context.Context, model, prompt string) (string, time.Duration, error) {
	if strings.TrimSpace(c.Token) == "" {
		return "", 0, errors.New("GitHub Models token is empty")
	}
	if strings.TrimSpace(model) == "" {
		return "", 0, errors.New("GitHub Models model is empty")
	}
	const api = "https://models.inference.ai.azure.com/chat/completions"
	payload, err := json.Marshal(struct {
		Messages []TextMessage `json:"messages"`
		Model    string        `json:"model"`
	}{
		Messages: []TextMessage{{Role: RoleUser, Content: prompt}},
		Model:    model,
	})
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api, bytes.NewReader(payload))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	started := time.Now()
	resp, err := essentials.HTTPClient.Do(req)
	if err != nil {
		return "", time.Since(started), err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", time.Since(started), fmt.Errorf("GitHub Models HTTP %d", resp.StatusCode)
	}
	var result Results
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&result); err != nil {
		return "", time.Since(started), err
	}
	elapsed := time.Since(started)
	if len(result.Choices) == 0 {
		return "", elapsed, errors.New("GitHub Models response contained no choices")
	}
	_, content := splitThinkContent(result.Choices[0].Message.Content)
	text := strings.TrimSpace(content)
	if text == "" {
		return "", elapsed, errors.New("GitHub Models returned no text")
	}
	return text, elapsed, nil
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
