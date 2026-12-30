package chatai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
)

const GrokModel = "grok-4.7-latest"
const grokEndpoint = "https://api.grok.com/v1/responses"

var grokEffortArgument = regexp.MustCompile(`(?i)^\s*(low|medium|high|xhigh)(?:\s+|$)`)

type Grok struct {
	Enabled         bool
	Args            []string
	APIKey          string
	ReasoningEffort string
}

func (g *Grok) ParsePrompt(message []bot.Segment) ([]bot.Segment, string) {
	cleaned, level := parseEffort(message, grokEffortArgument)
	if level == "" {
		level = g.ReasoningEffort
	}
	return cleaned, level
}

type grokInput struct {
	Role    Role `json:"role"`
	Content any  `json:"content"` // A text string or an ordered list of multimodal parts.
}

type grokPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

func grokImageURL(mime string, data []byte) string {
	var out strings.Builder
	prefix := "data:" + mime + ";base64,"
	out.Grow(len(prefix) + base64.StdEncoding.EncodedLen(len(data)))
	out.WriteString(prefix)
	encoder := base64.NewEncoder(base64.StdEncoding, &out)
	encoder.Write(data)
	encoder.Close()
	return out.String()
}

func grokInputs(ctx context.Context, turns []Turn) ([]grokInput, error) {
	images, err := newImageBudget(turns)
	if err != nil {
		return nil, err
	}
	input := make([]grokInput, 0, len(turns))
	for _, turn := range turns {
		if len(turn.Content) == 0 {
			continue
		}
		if len(turn.Content) == 1 && turn.Content[0].Type == bot.TextKind {
			input = append(input, grokInput{turn.Role, turn.Content[0].Text})
			continue
		}
		parts := make([]grokPart, 0, len(turn.Content))
		for _, seg := range turn.Content {
			switch seg.Type {
			case bot.TextKind:
				parts = append(parts, grokPart{Type: "input_text", Text: seg.Text})
			case bot.ImageKind:
				data, mime, err := images.fetch(ctx, seg.URI)
				if err != nil {
					return nil, err
				}
				parts = append(parts, grokPart{Type: "input_image", ImageURL: grokImageURL(mime, data)})
			}
		}
		input = append(input, grokInput{turn.Role, parts})
	}
	return input, nil
}

func (g *Grok) RequireConversation(ctx context.Context, turns []Turn, effort string) ([]string, error) {
	input, err := grokInputs(ctx, turns)
	if err != nil {
		return nil, err
	}
	if len(input) == 0 {
		return nil, errors.New("empty Grok prompt")
	}
	payload, err := json.Marshal(map[string]any{
		"model":     GrokModel,
		"input":     input,
		"reasoning": map[string]string{"effort": effort},
		"store":     false,
		"tools": []map[string]string{
			{"type": "web_search"},
			{"type": "x_search"},
			{"type": "code_interpreter"},
			{"type": "image_generation"},
		},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, grokEndpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+g.APIKey)
	req.Header.Set("Content-Type", "application/json")
	// Long reasoning calls share the ChatAI deadline and the existing connection pool.
	client := http.Client{
		Transport:     essentials.HTTPClient.Transport,
		Timeout:       3 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Grok HTTP %d", resp.StatusCode)
	}
	var result struct {
		Status string
		Output []struct {
			Type, Role, Status string
			Content            []struct{ Type, Text string }
			Result             json.RawMessage
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&result); err != nil {
		return nil, err
	}
	elapsed := time.Since(started)
	if result.Status != "" && result.Status != "completed" {
		return nil, errors.New("incomplete Grok response")
	}
	var answer strings.Builder
	var images []string
	for _, item := range result.Output {
		if item.Type == "image_generation_call" && item.Status == "completed" {
			// Only image results contain base64 data. Other tools can return
			// structured results that are internal to Grok.
			var image string
			if err := json.Unmarshal(item.Result, &image); err == nil && len(image) > 0 {
				decoder := base64.NewDecoder(base64.StdEncoding, strings.NewReader(image))
				if n, err := io.Copy(io.Discard, decoder); err == nil && n > 0 {
					images = append(images, "base64://"+image)
				}
			}
			continue
		}
		if item.Type != "message" || item.Role != "assistant" {
			continue
		}
		for _, part := range item.Content {
			if part.Type == "output_text" {
				answer.WriteString(part.Text)
			}
		}
	}
	text := strings.TrimSpace(essentials.RemoveMarkdown(answer.String()))
	if text == "" && len(images) == 0 {
		return nil, errors.New("missing Grok answer")
	}
	header := fmt.Sprintf("%s\n[%s] [%s] answer:", ThinkingTime(elapsed), GrokModel, effort)
	if text != "" {
		header += "\n" + text
	}
	return append([]string{header}, images...), nil
}

func (g *Grok) CompleteText(ctx context.Context, effort, prompt string) (string, time.Duration, error) {
	if strings.TrimSpace(g.APIKey) == "" {
		return "", 0, errors.New("Grok API key is empty")
	}
	if effort == "" {
		effort = g.ReasoningEffort
	}
	if effort == "" {
		effort = "medium"
	}
	payload, err := json.Marshal(map[string]any{
		"model":     GrokModel,
		"input":     []grokInput{{Role: RoleUser, Content: prompt}},
		"reasoning": map[string]string{"effort": effort},
		"store":     false,
	})
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, grokEndpoint, bytes.NewReader(payload))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Authorization", "Bearer "+g.APIKey)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{
		Transport:     essentials.HTTPClient.Transport,
		Timeout:       3 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return "", time.Since(started), err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", time.Since(started), fmt.Errorf("Grok HTTP %d", resp.StatusCode)
	}
	var result struct {
		Status string
		Output []struct {
			Type, Role string
			Content    []struct{ Type, Text string }
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&result); err != nil {
		return "", time.Since(started), err
	}
	elapsed := time.Since(started)
	if result.Status != "" && result.Status != "completed" {
		return "", elapsed, errors.New("incomplete Grok response")
	}
	var answer strings.Builder
	for _, item := range result.Output {
		if item.Type != "message" || item.Role != "assistant" {
			continue
		}
		for _, part := range item.Content {
			if part.Type == "output_text" {
				answer.WriteString(part.Text)
			}
		}
	}
	text := strings.TrimSpace(answer.String())
	if text == "" {
		return "", elapsed, errors.New("missing Grok answer")
	}
	return text, elapsed, nil
}
