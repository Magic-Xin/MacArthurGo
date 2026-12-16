package plugins

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
)

type signerPlugin struct {
	address, token string
	client         *http.Client
}

func registerSigner() error {
	s := newSignerPlugin(base.Config.SignServer)
	if s == nil {
		return nil
	}
	return essentials.Register(&essentials.Plugin{
		Name: "SignServer", Enabled: true, CommandsOnly: true,
		Args: []string{"/signer", "/sign"}, Handler: s,
	})
}

func newSignerPlugin(cfg base.SignServerConfig) *signerPlugin {
	if strings.TrimSpace(cfg.Address) == "" {
		return nil
	}
	return &signerPlugin{
		address: strings.TrimRight(cfg.Address, "/"), token: cfg.AuthToken,
		client: &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (s *signerPlugin) ReceiveMessage(m *bot.Message, send bot.Session) {
	if s == nil || s.address == "" || len(essentials.SplitArgument(m.Args)) != 0 {
		return
	}
	var text string
	var err error
	switch m.Command {
	case "/signer":
		text, err = s.info(send.Ctx)
	case "/sign":
		text, err = s.selfTest(send.Ctx)
	default:
		return
	}
	if send.Ctx.Err() != nil {
		return
	}
	if err != nil {
		// Do not expose the endpoint, token, or server response in chat.
		text = "SignServer 请求失败，请稍后重试。"
	}
	send.Reply(m, bot.Text(text))
}

func (s *signerPlugin) request(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, s.address+path, nil)
	if err != nil {
		return err
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("signserver HTTP %d", resp.StatusCode)
	}
	const limit = 4096
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("oversized signserver response")
	}
	return json.Unmarshal(data, out)
}

func formatSignTime(ns uint64) string {
	if ns == 0 {
		return "0ns"
	}
	if ns < uint64(time.Minute) {
		return time.Duration(ns).String()
	}
	// Keep long timings in seconds instead of switching to minutes or hours.
	seconds := fmt.Sprintf("%d.%09d", ns/1e9, ns%1e9)
	return strings.TrimSuffix(strings.TrimRight(seconds, "0"), ".") + "s"
}

func (s *signerPlugin) info(ctx context.Context) (string, error) {
	var info struct {
		Count  *uint64 `json:"count"`
		P05    *uint64 `json:"p05_ns"`
		P50    *uint64 `json:"p50_ns"`
		P95    *uint64 `json:"p95_ns"`
		Uptime *uint64 `json:"uptime_seconds"`
	}
	if err := s.request(ctx, http.MethodGet, "/api/sign/info", &info); err != nil {
		return "", err
	}
	if info.Count == nil || info.P05 == nil || info.P50 == nil || info.P95 == nil || info.Uptime == nil {
		return "", errors.New("incomplete signserver stats")
	}
	u := *info.Uptime
	return fmt.Sprintf("SecSign:\n  Count: %d\n  AvgTimeCost:\n    [P05]: %s\n    [P50]: %s\n    [P95]: %s\nUptime: %dd %dh %dm %ds",
		*info.Count, formatSignTime(*info.P05), formatSignTime(*info.P50), formatSignTime(*info.P95),
		u/86400, u/3600%24, u/60%60, u%60), nil
}

func (s *signerPlugin) selfTest(ctx context.Context) (string, error) {
	var result struct {
		Origin   string  `json:"origin"`
		Signed   string  `json:"signed"`
		TimeCost *uint64 `json:"time_cost_ns"`
	}
	if err := s.request(ctx, http.MethodPost, "/api/sign/self-test", &result); err != nil {
		return "", err
	}
	if result.TimeCost == nil || result.Origin == "" || result.Signed == "" {
		return "", errors.New("incomplete signserver self-test")
	}
	if _, err := hex.DecodeString(result.Origin); err != nil {
		return "", err
	}
	if _, err := hex.DecodeString(result.Signed); err != nil {
		return "", err
	}
	return fmt.Sprintf("Origin: %s\nSigned: %s\nTimeCost: %s", result.Origin, result.Signed, formatSignTime(*result.TimeCost)), nil
}
