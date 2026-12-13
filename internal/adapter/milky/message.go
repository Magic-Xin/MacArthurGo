package milky

import (
	"context"
	"encoding/json"
	"errors"
)

type Ref struct {
	Scene string `json:"message_scene"`
	Peer  int64  `json:"peer_id"`
	Seq   int64  `json:"message_seq"`
}

type Message struct {
	Ref
	Sender   int64      `json:"sender_id"`
	Time     int64      `json:"time"`
	Friend   Contact    `json:"friend"`
	Member   Contact    `json:"group_member"`
	Segments []Incoming `json:"segments"`
}
type Incoming struct {
	Type string `json:"type"`
	Data struct {
		Text     string `json:"text"`
		UserID   int64  `json:"user_id"`
		Seq      int64  `json:"message_seq"`
		Face     string `json:"face_id"`
		TempURL  string `json:"temp_url"`
		Resource string `json:"resource_id"`
		Forward  string `json:"forward_id"`
		JSON     string `json:"json_payload"`
	} `json:"data"`
}

func DecodeEvent(raw []byte) (int64, *Message, error) {
	var e struct {
		Type string          `json:"event_type"`
		Self int64           `json:"self_id"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return 0, nil, err
	}
	if e.Type != "message_receive" {
		return e.Self, nil, nil
	}
	var msg Message
	if err := json.Unmarshal(e.Data, &msg); err != nil {
		return 0, nil, err
	}
	if msg.Sender == e.Self || (msg.Scene != "friend" && msg.Scene != "group") {
		return e.Self, nil, nil
	}
	if e.Self <= 0 || msg.Seq <= 0 || msg.Peer <= 0 || msg.Sender <= 0 || (msg.Scene == "friend" && msg.Peer != msg.Sender) {
		return 0, nil, errors.New("invalid message identity")
	}
	return e.Self, &msg, nil
}

func (c *Client) GetMessage(ctx context.Context, ref Ref) (Message, error) {
	var r struct{ Message Message }
	if ref.Peer <= 0 || ref.Seq <= 0 || (ref.Scene != "group" && ref.Scene != "friend") {
		return Message{}, errors.New("invalid message reference")
	}
	if err := c.call(ctx, "get_message", ref, &r); err != nil {
		return Message{}, err
	}
	if r.Message.Ref != ref || r.Message.Sender <= 0 {
		return Message{}, errors.New("mismatched message reference")
	}
	return r.Message, nil
}

type HistoryPage struct {
	Messages []Message `json:"messages"`
	Next     *int64    `json:"next_message_seq"`
}

func (c *Client) GroupHistory(ctx context.Context, group, start int64, limit int) (HistoryPage, error) {
	var r HistoryPage
	if group <= 0 || start < 0 || limit < 1 || limit > 30 {
		return r, errors.New("invalid group history range")
	}
	err := c.call(ctx, "get_history_messages", struct {
		Scene string `json:"message_scene"`
		Peer  int64  `json:"peer_id"`
		Start int64  `json:"start_message_seq,omitempty"`
		Limit int    `json:"limit"`
	}{"group", group, start, limit}, &r)
	if err != nil {
		return r, err
	}
	if r.Messages == nil || (r.Next != nil && (*r.Next <= 0 || start > 0 && *r.Next >= start)) {
		return r, errors.New("invalid history page or cursor")
	}
	for _, m := range r.Messages {
		if m.Scene != "group" || m.Peer != group || m.Seq <= 0 {
			return r, errors.New("mismatched group history")
		}
	}
	return r, nil
}
