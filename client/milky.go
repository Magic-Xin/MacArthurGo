package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"MacArthurGo/internal/adapter/milky"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
)

func (c *Client) Upload(ctx context.Context, m *structs.MessageStruct, path, name string) error {
	t := milky.Target{UserID: m.UserId}
	if m.MessageType == "group" {
		t = milky.Target{GroupID: m.GroupId}
	}
	return c.api.UploadFile(ctx, t, path, name)
}

// pluginMessage is the temporary compatibility boundary for existing plugins.
// Keep protocol identifiers as int64 until explicitly formatting CQ string fields.
func pluginMessage(self int64, m milky.Message) structs.MessageStruct {
	p := structs.MessageStruct{SelfId: self, PostType: "message", Time: m.Time, MessageId: m.Seq, UserId: m.Sender, MessageType: "private"}
	contact := m.Friend
	if m.Scene == "group" {
		p.MessageType = "group"
		p.GroupId = m.Peer
		contact = m.Member
	}
	p.Sender.UserId = m.Sender
	p.Sender.Nickname = contact.Nickname
	p.Sender.Card = contact.Card
	var raw strings.Builder
	for _, s := range m.Segments {
		d := s.Data
		var segment cqcode.ArrayMessage
		switch s.Type {
		case "text":
			segment = *cqcode.Text(d.Text)
			raw.WriteString(d.Text)
		case "mention":
			segment = *cqcode.At(strconv.FormatInt(d.UserID, 10))
		case "mention_all":
			segment = *cqcode.At("all")
		case "reply":
			segment = *cqcode.Reply(strconv.FormatInt(d.Seq, 10))
		case "face":
			segment = cqcode.ArrayMessage{Type: "face", Data: map[string]any{"id": d.Face}}
		case "image", "record", "video":
			if !webURL(d.TempURL) {
				continue
			}
			segment = cqcode.ArrayMessage{Type: s.Type, Data: map[string]any{"url": d.TempURL, "file": d.TempURL, "resource_id": d.Resource}}
		case "forward":
			segment = cqcode.ArrayMessage{Type: "forward", Data: map[string]any{"id": d.Forward}}
		case "light_app":
			segment = cqcode.ArrayMessage{Type: "json", Data: map[string]any{"data": d.JSON}}
		default:
			continue
		}
		p.Message = append(p.Message, segment)
	}
	p.RawMessage = raw.String()
	return p
}

func webURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

func outgoing(segments []cqcode.ArrayMessage) ([]milky.Outgoing, error) {
	var result []milky.Outgoing
	for _, s := range segments {
		kind := s.Type
		var data any
		switch kind {
		case "text":
			v, _ := s.Data["text"].(string)
			if v == "" {
				continue
			}
			data = map[string]string{"text": v}
		case "reply", "at":
			key, field := "id", "message_seq"
			if kind == "at" {
				key, field, kind = "qq", "user_id", "mention"
				if s.Data[key] == "all" {
					kind = "mention_all"
					data = struct{}{}
					break
				}
			}
			id, err := strconv.ParseInt(fmt.Sprint(s.Data[key]), 10, 64)
			if err != nil || id <= 0 {
				return nil, fmt.Errorf("invalid %s id", kind)
			}
			data = map[string]int64{field: id}
		case "face":
			data = map[string]string{"face_id": fmt.Sprint(s.Data["id"])}
		case "image", "record", "video":
			uri, _ := s.Data["file"].(string)
			if uri == "" {
				uri, _ = s.Data["url"].(string)
			}
			uri = strings.TrimSpace(uri)
			if !webURL(uri) && !strings.HasPrefix(uri, "base64://") {
				return nil, errors.New("invalid media URI")
			}
			data = map[string]string{"uri": uri}
		default:
			return nil, fmt.Errorf("unsupported outgoing segment %q", kind)
		}
		result = append(result, milky.Outgoing{Type: kind, Data: data})
	}
	return result, nil
}

func forward(nodes []structs.ForwardNode) ([]milky.Outgoing, error) {
	var messages []milky.ForwardNode
	for _, n := range nodes {
		uid, err := strconv.ParseInt(n.Data.Uin, 10, 64)
		if err != nil || uid <= 0 {
			return nil, errors.New("invalid forward sender")
		}
		segments, err := outgoing(n.Data.Content)
		if err != nil {
			return nil, err
		}
		if len(segments) > 0 {
			messages = append(messages, milky.ForwardNode{UserID: uid, Name: n.Data.Name, Segments: segments})
		}
	}
	if len(messages) == 0 {
		return nil, errors.New("empty forward")
	}
	return []milky.Outgoing{{Type: "forward", Data: map[string]any{"messages": messages}}}, nil
}

// Only local plugin commands reach this switch. No user-supplied path is sent
// to the server, and remote WebSocket frames cannot synthesize plugin echoes.
type command struct {
	Action string
	Echo   string
	Params struct {
		structs.Message
		Messages  []structs.ForwardNode `json:"messages"`
		MessageID int64                 `json:"message_id"`
		Cursor    int64                 `json:"start_message_seq"`
		Limit     int                   `json:"limit"`
	}
}

func (c *Client) execute(ctx context.Context, cmd command) (any, error) {
	p := cmd.Params
	switch cmd.Action {
	case "get_login_info":
		a, err := c.api.Login(ctx)
		return map[string]any{"user_id": a.UIN, "nickname": a.Nickname}, err
	case "get_friend_list":
		return c.api.Friends(ctx)
	case "get_group_list":
		return c.api.Groups(ctx)
	case "get_group_member_list":
		return c.api.Members(ctx, p.GroupId)
	case "friend_poke", "group_poke":
		return nil, c.api.Nudge(ctx, p.GroupId, p.UserId)
	case "send_msg", "send_group_forward_msg", "send_private_forward_msg":
		var target milky.Target
		if cmd.Action == "send_group_forward_msg" || cmd.Action == "send_msg" && p.MessageType == "group" {
			target.GroupID = p.GroupId
		} else if cmd.Action == "send_private_forward_msg" || p.MessageType == "private" {
			target.UserID = p.UserId
		}
		var segments []milky.Outgoing
		var err error
		if cmd.Action == "send_msg" {
			segments, err = outgoing(p.Message.Message)
		} else {
			segments, err = forward(p.Messages)
		}
		if err != nil {
			return nil, &milky.Rejection{Code: -400, Message: err.Error()}
		}
		r, err := c.api.Send(ctx, target, segments)
		return map[string]int64{"message_id": r.Seq, "time": r.Time}, err
	case "get_msg":
		ref := milky.Ref{Scene: "friend", Peer: p.UserId, Seq: p.MessageID}
		if p.GroupId > 0 {
			ref.Scene = "group"
			ref.Peer = p.GroupId
		}
		msg, err := c.api.GetMessage(ctx, ref)
		if err != nil {
			return nil, err
		}
		return pluginMessage(0, msg), nil
	case "get_history_messages":
		page, err := c.api.GroupHistory(ctx, p.GroupId, p.Cursor, p.Limit)
		if err != nil {
			return nil, err
		}
		messages := make([]structs.MessageStruct, 0, len(page.Messages))
		for _, m := range page.Messages {
			messages = append(messages, pluginMessage(0, m))
		}
		return map[string]any{"messages": messages, "next_message_seq": page.Next}, nil
	default:
		return nil, fmt.Errorf("unsupported plugin command %q", cmd.Action)
	}
}

func (c *Client) runActions(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case payload := <-c.outbound:
			if len(payload) == 0 {
				continue
			}
			var cmd command
			if err := json.Unmarshal(payload, &cmd); err != nil {
				log.Printf("Invalid plugin command: %v", err)
				continue
			}
			data, err := c.execute(ctx, cmd)
			status, code, detail := "ok", 0, ""
			if err != nil {
				log.Printf("Milky %s: %v", cmd.Action, err)
				status, code, detail = "failed", -1, "Milky request failed"
				var rejected *milky.Rejection
				if errors.As(err, &rejected) {
					code, detail = rejected.Code, rejected.Message
				} else if strings.HasPrefix(cmd.Action, "send_") {
					// A lost receipt is not evidence that a message was not delivered.
					status, code = "unknown", 0
				}
			}
			if cmd.Echo == "" {
				continue
			}
			receipt, err := json.Marshal(map[string]any{"echo": cmd.Echo, "status": status, "retcode": code, "message": detail, "data": data})
			if err != nil {
				log.Printf("Encode plugin result: %v", err)
				continue
			}
			select {
			case c.results <- receipt:
			case <-ctx.Done():
				return
			case <-time.After(writeTimeout):
				// A plugin may be blocked writing to the full outbound queue.
				log.Printf("Plugin result queue full, dropped %s result", cmd.Action)
			}
		}
	}
}
