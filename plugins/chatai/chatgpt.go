package chatai

import (
	"MacArthurGo/plugins/essentials"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/sashabaranov/go-openai"
)

type ChatGPT struct {
	Enabled bool
	Args    []string
	Model   string
	ApiKey  string
}

func (c *ChatGPT) RequireConversation(ctx context.Context, conversation []TextMessage) []string {
	var res []string
	config := openai.DefaultConfig(c.ApiKey)
	config.HTTPClient = essentials.HTTPClient
	client := openai.NewClientWithConfig(config)
	messages := make([]openai.ChatCompletionMessage, 0, len(conversation))
	for _, message := range conversation {
		messages = append(messages, openai.ChatCompletionMessage{Role: string(message.Role), Content: message.Content})
	}
	request := openai.ChatCompletionRequest{Model: c.Model, Messages: messages}
	started := time.Now()
	resp, err := client.CreateChatCompletion(ctx, request)
	elapsed := time.Since(started)

	if err != nil {
		log.Printf("ChatCompletion error: %v", err)
		res = append(res, fmt.Sprintf("ChatCompletion error: %v", err))
		return res
	}
	if len(resp.Choices) == 0 {
		res = append(res, "ChatCompletion error: response contained no choices")
		return res
	}

	res = append(res, ThinkingTime(elapsed)+"\n"+c.Model+": "+resp.Choices[0].Message.Content)
	return res
}

func (c *ChatGPT) CompleteText(ctx context.Context, prompt string) (string, time.Duration, error) {
	if strings.TrimSpace(c.ApiKey) == "" {
		return "", 0, errors.New("ChatGPT API key is empty")
	}
	if strings.TrimSpace(c.Model) == "" {
		return "", 0, errors.New("ChatGPT model is empty")
	}
	config := openai.DefaultConfig(c.ApiKey)
	config.HTTPClient = essentials.HTTPClient
	client := openai.NewClientWithConfig(config)
	request := openai.ChatCompletionRequest{
		Model:    c.Model,
		Messages: []openai.ChatCompletionMessage{{Role: string(RoleUser), Content: prompt}},
	}
	started := time.Now()
	resp, err := client.CreateChatCompletion(ctx, request)
	elapsed := time.Since(started)
	if err != nil {
		return "", elapsed, err
	}
	if len(resp.Choices) == 0 {
		return "", elapsed, errors.New("ChatGPT response contained no choices")
	}
	text := strings.TrimSpace(resp.Choices[0].Message.Content)
	if text == "" {
		return "", elapsed, errors.New("ChatGPT returned no text")
	}
	return text, elapsed, nil
}
