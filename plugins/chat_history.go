package plugins

import (
	"encoding/json"
	"errors"
	"time"

	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
)

type savedTurn struct {
	Sender int64
	Name   string
	Text   string
}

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

// Only store text from nodes constructed by this process. Never persist
// remote media credentials, image payloads or sender identities from cards.
func historySnapshot(nodes []bot.Node) []byte {
	var turns []savedTurn
	if len(nodes) > 100 {
		return nil
	}
	for _, n := range nodes {
		id := n.UserID
		if id <= 0 {
			return nil
		}
		var text string
		for _, s := range n.Segments {
			if s.Type == "text" {
				v := s.Text
				text += v
			}
		}
		if text != "" {
			turns = append(turns, savedTurn{id, n.Name, text})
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

func (c *ChatAI) restoreConversation(m *bot.Message, seq int64) (*chatQuote, error) {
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
	quote := &chatQuote{forwarded: true}
	for _, turn := range turns {
		content := []bot.Segment{bot.Text(turn.Text)}
		source := &bot.Message{UserID: turn.Sender, Args: content}
		source.Sender.Nickname = turn.Name
		quote.sources = append(quote.sources, source)
		quote.turns = append(quote.turns, chatai.Turn{Role: chatSenderRole(turn.Sender, ref.Self), Content: content})
	}
	return quote, nil
}
