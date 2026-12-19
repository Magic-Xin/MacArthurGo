// Package milky implements the bot API over Milky HTTP and decodes event frames.
package milky

import (
	"MacArthurGo/internal/bot"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	base, token string
	http        *http.Client
}

func New(base, token string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Client) EventURL() string {
	return "ws" + strings.TrimPrefix(c.base, "http") + "/event"
}

func (c *Client) call(ctx context.Context, method string, params, output any) error {
	timeout := 45 * time.Second
	if strings.HasPrefix(method, "upload_") {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", method, resp.StatusCode)
	}
	const limit = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if len(raw) > limit {
		return fmt.Errorf("%s: oversized response", method)
	}
	var envelope struct {
		Status  string
		Retcode *int
		Message string
		Data    json.RawMessage
	}
	if err = json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if envelope.Retcode == nil {
		return errors.New("missing Milky retcode")
	}
	if envelope.Status == "failed" || *envelope.Retcode != 0 {
		return &bot.Rejection{Code: *envelope.Retcode, Message: envelope.Message}
	}
	if envelope.Status != "ok" || len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return fmt.Errorf("%s: bad Milky response", method)
	}
	if output == nil {
		return nil
	}
	return json.Unmarshal(envelope.Data, output)
}

func sceneName(t bot.Target) (string, error) {
	switch {
	case t.GroupID > 0 && t.UserID == 0:
		return "group", nil
	case t.UserID > 0 && t.GroupID == 0:
		return "private", nil
	default:
		return "", errors.New("invalid message destination")
	}
}

func (c *Client) Send(ctx context.Context, t bot.Target, parts []bot.Segment) (r bot.Receipt, err error) {
	scene, err := sceneName(t)
	if err != nil {
		return r, err
	}
	segments, err := encode(parts)
	if err != nil {
		return r, &bot.Rejection{Code: -400, Message: err.Error()}
	}
	err = c.call(ctx, "send_"+scene+"_message", struct {
		bot.Target
		Message []outgoing `json:"message"`
	}{t, segments}, &r)
	if err == nil && r.Seq <= 0 {
		err = errors.New("missing send receipt sequence")
	}
	return
}

func (c *Client) UploadFile(ctx context.Context, t bot.Target, path, name string) error {
	scene, err := sceneName(t)
	if err != nil {
		return err
	}
	uri := url.URL{Scheme: "file", Path: path}
	if !strings.HasPrefix(path, "/") || name == "" {
		return errors.New("expected absolute upload path and filename")
	}
	return c.call(ctx, "upload_"+scene+"_file", struct {
		bot.Target
		URI  string `json:"file_uri"`
		Name string `json:"file_name"`
	}{t, uri.String(), name}, nil)
}

// Milky uses a decimal Unicode code point for an emoji reaction.
func (c *Client) React(ctx context.Context, group, seq int64, emoji rune) error {
	if group <= 0 || seq <= 0 || emoji <= 0 {
		return errors.New("invalid group reaction")
	}
	return c.call(ctx, "send_group_message_reaction", map[string]any{
		"group_id": group, "message_seq": seq, "reaction_type": "emoji",
		"reaction": strconv.FormatInt(int64(emoji), 10), "is_add": true,
	}, nil)
}

func (c *Client) Nudge(ctx context.Context, group, user int64) error {
	if user <= 0 || group < 0 {
		return errors.New("invalid nudge destination")
	}
	method := "send_friend_nudge"
	if group > 0 {
		method = "send_group_nudge"
	}
	return c.call(ctx, method, bot.Target{GroupID: group, UserID: user}, nil)
}

func (c *Client) Login(ctx context.Context) (a bot.Account, err error) {
	err = c.call(ctx, "get_login_info", struct{}{}, &a)
	if err == nil && a.UIN <= 0 {
		err = errors.New("invalid login account")
	}
	return
}

func (c *Client) Friends(ctx context.Context) ([]bot.Contact, error) {
	var r struct{ Friends []bot.Contact }
	err := c.call(ctx, "get_friend_list", struct{}{}, &r)
	if err == nil && r.Friends == nil {
		err = errors.New("missing friends in Milky response")
	}
	return r.Friends, err
}
func (c *Client) Groups(ctx context.Context) ([]bot.Contact, error) {
	var r struct{ Groups []bot.Contact }
	err := c.call(ctx, "get_group_list", struct{}{}, &r)
	if err == nil && r.Groups == nil {
		err = errors.New("missing groups in Milky response")
	}
	return r.Groups, err
}
func (c *Client) Members(ctx context.Context, group int64) ([]bot.Contact, error) {
	var r struct{ Members []bot.Contact }
	err := c.call(ctx, "get_group_member_list", bot.Target{GroupID: group}, &r)
	if err == nil && r.Members == nil {
		err = errors.New("missing members in Milky response")
	}
	return r.Members, err
}
