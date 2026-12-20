// Package bot defines the messages and operations shared by plugins and adapters.
package bot

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

type Scene string

const (
	Group  Scene = "group"
	Friend Scene = "friend"
)

type Target struct {
	GroupID int64 `json:"group_id,omitempty"`
	UserID  int64 `json:"user_id,omitempty"`
}

type Ref struct {
	Scene Scene `json:"message_scene"`
	Peer  int64 `json:"peer_id"`
	Seq   int64 `json:"message_seq"`
}

type Message struct {
	SelfID, UserID, GroupID, Seq, Time int64
	Scene                              Scene
	Sender                             Contact
	Segments                           []Segment
	PlainText                          string
	Command                            string
	Args                               []Segment
}

func (m *Message) Target() Target {
	switch m.Scene {
	case Group:
		return Target{GroupID: m.GroupID}
	case Friend:
		return Target{UserID: m.UserID}
	default:
		return Target{}
	}
}

func (m *Message) Reference(seq int64) Ref {
	peer := m.UserID
	if m.Scene == Group {
		peer = m.GroupID
	}
	return Ref{Scene: m.Scene, Peer: peer, Seq: seq}
}

type Kind string

const (
	TextKind       Kind = "text"
	MentionKind    Kind = "mention"
	MentionAllKind Kind = "mention_all"
	ReplyKind      Kind = "reply"
	FaceKind       Kind = "face"
	ImageKind      Kind = "image"
	AudioKind      Kind = "record"
	VideoKind      Kind = "video"
	ForwardKind    Kind = "forward"
	AppKind        Kind = "light_app"
	MarkdownKind   Kind = "markdown"
)

type Segment struct {
	Type       Kind   `json:"type"`
	Text       string `json:"text,omitempty"`
	URI        string `json:"uri,omitempty"`
	UserID     int64  `json:"user_id,omitempty"`
	Seq        int64  `json:"message_seq,omitempty"`
	FaceID     string `json:"face_id,omitempty"`
	ResourceID string `json:"resource_id,omitempty"`
	ForwardID  string `json:"forward_id,omitempty"`
	JSON       string `json:"json_payload,omitempty"`
	Nodes      []Node `json:"nodes,omitempty"`
}
type Node struct {
	SourceSeq int64 `json:"-"` // Original message for local history, never sent to Milky.
	UserID    int64
	Name      string
	Segments  []Segment
}

func Text(s string) Segment    { return Segment{Type: TextKind, Text: s} }
func Image(uri string) Segment { return Segment{Type: ImageKind, URI: uri} }
func Mention(id int64) Segment { return Segment{Type: MentionKind, UserID: id} }
func Reply(seq int64) Segment  { return Segment{Type: ReplyKind, Seq: seq} }

// Parse preserves the original text and removes the command only from Args.
func (m *Message) Parse() {
	var plain strings.Builder
	m.Command = ""
	m.Args = append([]Segment(nil), m.Segments...)
	for i, s := range m.Segments {
		if s.Type != TextKind {
			continue
		}
		plain.WriteString(s.Text)
		words := strings.Fields(s.Text)
		if m.Command == "" && len(words) > 0 && strings.HasPrefix(words[0], "/") {
			m.Command = words[0]
			m.Args[i].Text = strings.Join(words[1:], " ")
		}
	}
	m.PlainText = plain.String()
}

type Account struct {
	UIN      int64  `json:"uin"`
	Nickname string `json:"nickname"`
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
type Receipt struct {
	Seq  int64 `json:"message_seq"`
	Time int64 `json:"time"`
}
type HistoryPage struct {
	Messages []Message
	Next     *int64
}

// Rejection means the send definitely failed. Other errors can be lost receipts.
type Rejection struct {
	Code    int
	Message string
}

func (r *Rejection) Error() string { return fmt.Sprintf("request rejected (code %d)", r.Code) }

type API interface {
	Login(context.Context) (Account, error)
	Friends(context.Context) ([]Contact, error)
	Groups(context.Context) ([]Contact, error)
	Members(context.Context, int64) ([]Contact, error)
	GetMessage(context.Context, Ref) (Message, error)
	GroupHistory(context.Context, int64, int64, int) (HistoryPage, error)
	Send(context.Context, Target, []Segment) (Receipt, error)
	React(context.Context, int64, int64, rune) error
	Nudge(context.Context, int64, int64) error
	UploadFile(context.Context, Target, string, string) error
}

// Session binds plugin operations to the lifetime of the current task.
type Session struct {
	Ctx context.Context
	API API
}

// Acknowledge marks the incoming group message without making a successful
// reaction a prerequisite for handling the request.
func (s Session) Acknowledge(m *Message) {
	if m.Scene != Group || m.GroupID <= 0 || m.Seq <= 0 || s.Ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.Ctx, 2*time.Second)
	defer cancel()
	if err := s.API.React(ctx, m.GroupID, m.Seq, '👀'); err != nil && s.Ctx.Err() == nil {
		log.Printf("Group message reaction failed: %v", err)
	}
}

func (s Session) Send(m *Message, parts ...Segment) (Receipt, error) {
	if err := s.Ctx.Err(); err != nil {
		return Receipt{}, err
	}
	receipt, err := s.API.Send(s.Ctx, m.Target(), parts)
	if err != nil && s.Ctx.Err() == nil {
		log.Printf("Send %s message: %v", m.Scene, err)
	}
	return receipt, err
}
func (s Session) Reply(m *Message, parts ...Segment) (Receipt, error) {
	return s.Send(m, append([]Segment{Reply(m.Seq)}, parts...)...)
}
func (s Session) Forward(m *Message, nodes []Node) (Receipt, error) {
	return s.Send(m, Segment{Type: ForwardKind, Nodes: nodes})
}
func (s Session) Lookup(m *Message, seq int64) (Message, error) {
	return s.API.GetMessage(s.Ctx, m.Reference(seq))
}
