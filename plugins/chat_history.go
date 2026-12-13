package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
)

type savedTurn struct {
	Sender    int64
	Name      string
	Text      string
	SourceSeq int64       `json:",omitempty"`
	Parts     []savedPart `json:",omitempty"`
}

// Image markers refer to images in order in the original message.
type savedPart struct {
	Text  string `json:",omitempty"`
	Image bool   `json:",omitempty"`
}

var errChatImageUnavailable = errors.New("original image unavailable")

func (c *ChatAI) Run(send bot.Session) {
	if c.historyTTL > 0 {
		essentials.DeleteExpired(send.Ctx, "ai_forwards", "created", int64(c.historyTTL/time.Second), 1800)
	}
}

func conversationRef(m *bot.Message, seq int64) essentials.MessageRef {
	peer := m.UserID
	if m.Scene == "group" {
		peer = m.GroupID
	}
	return essentials.MessageRef{Self: m.SelfID, Scene: string(m.Scene), Peer: peer, Seq: seq}
}

// Store only text and local references to incoming images. Generated images
// have no source message and must not put their payloads in the database.
func historySnapshot(nodes []bot.Node) []byte {
	var turns []savedTurn
	if len(nodes) > 100 {
		return nil
	}
	for _, n := range nodes {
		if n.UserID <= 0 {
			return nil
		}
		turn := savedTurn{Sender: n.UserID, Name: n.Name}
		for _, s := range n.Segments {
			switch s.Type {
			case bot.TextKind:
				turn.Parts = append(turn.Parts, savedPart{Text: s.Text})
			case bot.ImageKind:
				if n.SourceSeq > 0 {
					turn.SourceSeq = n.SourceSeq
					turn.Parts = append(turn.Parts, savedPart{Image: true})
				}
			}
		}
		if turn.SourceSeq == 0 {
			// Preserve the existing text-only record format.
			for _, part := range turn.Parts {
				turn.Text += part.Text
			}
			turn.Parts = nil
		}
		if turn.Text != "" || len(turn.Parts) > 0 {
			turns = append(turns, turn)
		}
	}
	if len(turns) == 0 {
		return nil
	}
	data, err := json.Marshal(turns)
	if err != nil || len(data) > maxChatForwardBytes {
		return nil
	}
	return data
}

func (c *ChatAI) restoreConversation(m *bot.Message, seq int64, send bot.Session) (*chatQuote, error) {
	if c.historyTTL <= 0 {
		return nil, nil
	}
	ref := conversationRef(m, seq)
	data, err := essentials.LoadConversation(ref, c.historyTTL)
	if err != nil || len(data) == 0 {
		return nil, err
	}
	var turns []savedTurn
	if len(data) > maxChatForwardBytes || json.Unmarshal(data, &turns) != nil || len(turns) == 0 || len(turns) > 100 {
		return nil, errors.New("invalid conversation")
	}
	ctx, cancel := context.WithTimeout(send.Ctx, 30*time.Second)
	defer cancel()
	send.Ctx = ctx
	quote := &chatQuote{forwarded: true}
	for _, turn := range turns {
		content, err := turn.restoreContent(m, send)
		if err != nil {
			return nil, err
		}
		source := &bot.Message{UserID: turn.Sender, Seq: turn.SourceSeq, Args: content}
		source.Sender.Nickname = turn.Name
		quote.sources = append(quote.sources, source)
		quote.turns = append(quote.turns, chatai.Turn{Role: chatSenderRole(turn.Sender, ref.Self), Content: content})
	}
	return quote, nil
}

func (turn savedTurn) restoreContent(origin *bot.Message, send bot.Session) ([]bot.Segment, error) {
	if len(turn.Parts) == 0 {
		return []bot.Segment{bot.Text(turn.Text)}, nil
	}
	if turn.SourceSeq <= 0 {
		return nil, errChatImageUnavailable
	}
	// Resolve temporary URLs in the current chat only. Use the saved text,
	// since the original may still contain the command or a reply segment.
	msg, err := send.Lookup(origin, turn.SourceSeq)
	if err != nil || msg.Seq != turn.SourceSeq || msg.Scene != origin.Scene ||
		msg.GroupID != origin.GroupID || msg.UserID != turn.Sender {
		return nil, errChatImageUnavailable
	}
	var images []bot.Segment
	for _, segment := range msg.Segments {
		if segment.Type == bot.ImageKind {
			images = append(images, segment)
		}
	}
	content := make([]bot.Segment, 0, len(turn.Parts))
	for _, part := range turn.Parts {
		if !part.Image {
			content = append(content, bot.Text(part.Text))
			continue
		}
		if len(images) == 0 || images[0].URI == "" {
			return nil, errChatImageUnavailable
		}
		content = append(content, images[0])
		images = images[1:]
	}
	if len(images) > 0 {
		return nil, errChatImageUnavailable
	}
	return content, nil
}
