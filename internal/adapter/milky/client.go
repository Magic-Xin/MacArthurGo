// Package milky owns the HTTP wire protocol. No plugin actions or echoes cross
// this boundary. A failed transport does not imply that a send was rejected.
package milky

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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

type Rejection struct {
	Code    int
	Message string
}

func (r *Rejection) Error() string { return fmt.Sprintf("Milky rejected request (retcode %d)", r.Code) }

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
		return &Rejection{*envelope.Retcode, envelope.Message}
	}
	if envelope.Status != "ok" || len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return fmt.Errorf("%s: bad Milky response", method)
	}
	if output == nil {
		return nil
	}
	return json.Unmarshal(envelope.Data, output)
}

type Target struct {
	GroupID int64 `json:"group_id,omitempty"`
	UserID  int64 `json:"user_id,omitempty"`
}

func (t Target) scene() (string, error) {
	switch {
	case t.GroupID > 0 && t.UserID == 0:
		return "group", nil
	case t.UserID > 0 && t.GroupID == 0:
		return "private", nil
	default:
		return "", errors.New("invalid message destination")
	}
}

type Receipt struct {
	Seq  int64 `json:"message_seq"`
	Time int64 `json:"time"`
}
type ForwardNode struct {
	UserID   int64      `json:"user_id"`
	Name     string     `json:"sender_name"`
	Segments []Outgoing `json:"segments"`
}
type Outgoing struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

func (c *Client) Send(ctx context.Context, t Target, segments []Outgoing) (r Receipt, err error) {
	scene, err := t.scene()
	if err != nil {
		return r, err
	}
	if len(segments) == 0 {
		return r, errors.New("empty message")
	}
	err = c.call(ctx, "send_"+scene+"_message", struct {
		Target
		Message []Outgoing `json:"message"`
	}{t, segments}, &r)
	if err == nil && r.Seq <= 0 {
		err = errors.New("missing send receipt sequence")
	}
	return
}

func (c *Client) UploadFile(ctx context.Context, t Target, path, name string) error {
	scene, err := t.scene()
	if err != nil {
		return err
	}
	uri := url.URL{Scheme: "file", Path: path}
	if !strings.HasPrefix(path, "/") || name == "" {
		return errors.New("expected absolute upload path and filename")
	}
	return c.call(ctx, "upload_"+scene+"_file", struct {
		Target
		URI  string `json:"file_uri"`
		Name string `json:"file_name"`
	}{t, uri.String(), name}, nil)
}

func (c *Client) Nudge(ctx context.Context, group, user int64) error {
	if user <= 0 || group < 0 {
		return errors.New("invalid nudge destination")
	}
	method := "send_friend_nudge"
	if group > 0 {
		method = "send_group_nudge"
	}
	return c.call(ctx, method, Target{GroupID: group, UserID: user}, nil)
}

type Account struct {
	UIN      int64  `json:"uin"`
	Nickname string `json:"nickname"`
}

func (c *Client) Login(ctx context.Context) (a Account, err error) {
	err = c.call(ctx, "get_login_info", struct{}{}, &a)
	if err == nil && a.UIN <= 0 {
		err = errors.New("invalid login account")
	}
	return
}

type Contact struct {
	UserID         int64  `json:"user_id"`
	Nickname       string `json:"nickname"`
	Card           string `json:"card"`
	Remark         string `json:"remark"`
	GroupID        int64  `json:"group_id"`
	GroupName      string `json:"group_name"`
	MemberCount    int    `json:"member_count"`
	MaxMemberCount int    `json:"max_member_count"`
}

func (c *Client) Friends(ctx context.Context) ([]Contact, error) {
	var r struct{ Friends []Contact }
	err := c.call(ctx, "get_friend_list", struct{}{}, &r)
	if err == nil && r.Friends == nil {
		err = errors.New("missing friends in Milky response")
	}
	return r.Friends, err
}
func (c *Client) Groups(ctx context.Context) ([]Contact, error) {
	var r struct{ Groups []Contact }
	err := c.call(ctx, "get_group_list", struct{}{}, &r)
	if err == nil && r.Groups == nil {
		err = errors.New("missing groups in Milky response")
	}
	return r.Groups, err
}
func (c *Client) Members(ctx context.Context, group int64) ([]Contact, error) {
	var r struct{ Members []Contact }
	err := c.call(ctx, "get_group_member_list", Target{GroupID: group}, &r)
	if err == nil && r.Members == nil {
		err = errors.New("missing members in Milky response")
	}
	return r.Members, err
}
