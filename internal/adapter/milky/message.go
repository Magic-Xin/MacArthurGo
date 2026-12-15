package milky

import (
	"MacArthurGo/internal/bot"
	"context"
	"encoding/json"
	"errors"
	"strings"
)

type incomingMessage struct {
	bot.Ref
	Sender   int64       `json:"sender_id"`
	Time     int64       `json:"time"`
	Friend   bot.Contact `json:"friend"`
	Member   bot.Contact `json:"group_member"`
	Segments []incoming  `json:"segments"`
}
type incoming struct {
	Type string `json:"type"`
	Data struct {
		Text     string `json:"text"`
		Content  string `json:"content"`
		UserID   int64  `json:"user_id"`
		Seq      int64  `json:"message_seq"`
		Face     string `json:"face_id"`
		TempURL  string `json:"temp_url"`
		Resource string `json:"resource_id"`
		Forward  string `json:"forward_id"`
		JSON     string `json:"json_payload"`
	} `json:"data"`
}

func DecodeEvent(raw []byte) (*bot.Message, error) {
	var e struct {
		Type string          `json:"event_type"`
		Self int64           `json:"self_id"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, err
	}
	if e.Type != "message_receive" {
		return nil, nil
	}
	var msg incomingMessage
	if err := json.Unmarshal(e.Data, &msg); err != nil {
		return nil, err
	}
	if msg.Sender == e.Self || (msg.Scene != "friend" && msg.Scene != "group") {
		return nil, nil
	}
	if e.Self <= 0 || msg.Seq <= 0 || msg.Peer <= 0 || msg.Sender <= 0 || (msg.Scene == "friend" && msg.Peer != msg.Sender) {
		return nil, errors.New("invalid message identity")
	}
	m := msg.normalize(e.Self)
	m.Parse()
	return &m, nil
}

func (c *Client) GetMessage(ctx context.Context, ref bot.Ref) (bot.Message, error) {
	var r struct{ Message incomingMessage }
	if ref.Peer <= 0 || ref.Seq <= 0 || (ref.Scene != "group" && ref.Scene != "friend") {
		return bot.Message{}, errors.New("invalid message reference")
	}
	if err := c.call(ctx, "get_message", ref, &r); err != nil {
		return bot.Message{}, err
	}
	if r.Message.Ref != ref || r.Message.Sender <= 0 {
		return bot.Message{}, errors.New("mismatched message reference")
	}
	return r.Message.normalize(0), nil
}

type historyPage struct {
	Messages []incomingMessage `json:"messages"`
	Next     *int64            `json:"next_message_seq"`
}

func (c *Client) GroupHistory(ctx context.Context, group, start int64, limit int) (bot.HistoryPage, error) {
	var r historyPage
	if group <= 0 || start < 0 || limit < 1 || limit > 30 {
		return bot.HistoryPage{}, errors.New("invalid group history range")
	}
	err := c.call(ctx, "get_history_messages", struct {
		Scene string `json:"message_scene"`
		Peer  int64  `json:"peer_id"`
		Start int64  `json:"start_message_seq,omitempty"`
		Limit int    `json:"limit"`
	}{"group", group, start, limit}, &r)
	if err != nil {
		return bot.HistoryPage{}, err
	}
	if r.Messages == nil || (r.Next != nil && (*r.Next <= 0 || start > 0 && *r.Next >= start)) {
		return bot.HistoryPage{}, errors.New("invalid history page or cursor")
	}
	page := bot.HistoryPage{Next: r.Next, Messages: make([]bot.Message, 0, len(r.Messages))}
	for _, m := range r.Messages {
		if m.Scene != "group" || m.Peer != group || m.Seq <= 0 || m.Sender <= 0 {
			return bot.HistoryPage{}, errors.New("mismatched group history")
		}
		page.Messages = append(page.Messages, m.normalize(0))
	}
	return page, nil
}

func (m incomingMessage) normalize(self int64) bot.Message {
	p := bot.Message{SelfID: self, Seq: m.Seq, Scene: m.Scene, Time: m.Time, UserID: m.Sender, Sender: m.Friend}
	if m.Scene == bot.Group {
		p.GroupID = m.Peer
		p.Sender = m.Member
	}
	p.Sender.UserID = m.Sender
	for _, s := range m.Segments {
		d := s.Data
		seg := bot.Segment{Type: bot.Kind(s.Type)}
		switch seg.Type {
		case bot.TextKind:
			seg.Text = d.Text
		case bot.MarkdownKind:
			seg.Text = d.Content
		case bot.MentionKind:
			seg.UserID = d.UserID
		case bot.MentionAllKind:
		case bot.ReplyKind:
			seg.Seq = d.Seq
		case bot.FaceKind:
			seg.FaceID = d.Face
		case bot.ImageKind, bot.VideoKind, bot.AudioKind:
			if !webURL(d.TempURL) {
				continue
			}
			seg.URI, seg.ResourceID = d.TempURL, d.Resource
		case bot.ForwardKind:
			seg.ForwardID = d.Forward
		case bot.AppKind:
			seg.JSON = d.JSON
		default:
			continue
		}
		p.Segments = append(p.Segments, seg)
	}
	return p
}

func webURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

type outgoing struct {
	Type bot.Kind    `json:"type"`
	Data segmentData `json:"data"`
}
type segmentData struct {
	Text     string        `json:"text,omitempty"`
	UserID   int64         `json:"user_id,omitempty"`
	Seq      int64         `json:"message_seq,omitempty"`
	Face     string        `json:"face_id,omitempty"`
	URI      string        `json:"uri,omitempty"`
	Messages []forwardNode `json:"messages,omitempty"`
}
type forwardNode struct {
	UserID   int64      `json:"user_id"`
	Name     string     `json:"sender_name"`
	Segments []outgoing `json:"segments"`
}

func encode(parts []bot.Segment) ([]outgoing, error) {
	result := make([]outgoing, 0, len(parts))
	for _, s := range parts {
		var d segmentData
		switch s.Type {
		case bot.TextKind:
			if s.Text == "" {
				continue
			}
			d.Text = s.Text
		case bot.MentionKind:
			if s.UserID <= 0 {
				return nil, errors.New("invalid mention")
			}
			d.UserID = s.UserID
		case bot.MentionAllKind:
		case bot.ReplyKind:
			if s.Seq <= 0 {
				return nil, errors.New("invalid reply")
			}
			d.Seq = s.Seq
		case bot.FaceKind:
			if s.FaceID == "" {
				return nil, errors.New("missing face ID")
			}
			d.Face = s.FaceID
		case bot.ImageKind, bot.VideoKind, bot.AudioKind:
			d.URI = strings.TrimSpace(s.URI)
			if !webURL(d.URI) && !strings.HasPrefix(d.URI, "base64://") {
				return nil, errors.New("invalid media URI")
			}
		case bot.ForwardKind:
			if len(s.Nodes) == 0 {
				return nil, errors.New("missing forward nodes")
			}
			for _, n := range s.Nodes {
				if n.UserID <= 0 {
					return nil, errors.New("invalid forward sender")
				}
				for _, part := range n.Segments {
					if part.Type == bot.ForwardKind {
						return nil, errors.New("nested forward")
					}
				}
				segments, err := encode(n.Segments)
				if err != nil {
					return nil, err
				}
				d.Messages = append(d.Messages, forwardNode{n.UserID, n.Name, segments})
			}
		default:
			return nil, errors.New("unsupported outgoing segment")
		}
		result = append(result, outgoing{Type: s.Type, Data: d})
	}
	if len(result) == 0 {
		return nil, errors.New("empty message")
	}
	return result, nil
}
