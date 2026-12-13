package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"MacArthurGo/plugins/chatai"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
)

type savedTurn struct {
	Sender int64
	Name   string
	Text   string
}

func (c *ChatAI) Start(ctx context.Context, _ chan<- []byte) {
	if c.historyTTL > 0 {
		go essentials.DeleteExpired(ctx, "ai_forwards", "created", int64(c.historyTTL/time.Second), 1800)
	}
}

func conversationRef(m *structs.MessageStruct, seq int64) essentials.MessageRef {
	peer := m.UserId
	if m.MessageType == "group" {
		peer = m.GroupId
	}
	return essentials.MessageRef{Self: m.SelfId, Scene: m.MessageType, Peer: peer, Seq: seq}
}

// Only store text from nodes constructed by this process. Never persist
// remote media credentials, image payloads or sender identities from cards.
func historySnapshot(nodes []structs.ForwardNode) []byte {
	var turns []savedTurn
	if len(nodes) > 100 {
		return nil
	}
	for _, n := range nodes {
		id, err := strconv.ParseInt(n.Data.Uin, 10, 64)
		if err != nil || id <= 0 {
			return nil
		}
		var text string
		for _, s := range n.Data.Content {
			if s.Type == "text" {
				v, _ := s.Data["text"].(string)
				text += v
			}
		}
		if text != "" {
			turns = append(turns, savedTurn{id, n.Data.Name, text})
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

func (c *ChatAI) restoreConversation(m *structs.MessageStruct, seq int64) (*chatQuote, error) {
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
		content := []cqcode.ArrayMessage{*cqcode.Text(turn.Text)}
		source := &structs.MessageStruct{UserId: turn.Sender, CleanMessage: content}
		source.Sender.Nickname = turn.Name
		quote.sources = append(quote.sources, source)
		quote.turns = append(quote.turns, chatai.Turn{Role: chatSenderRole(turn.Sender, ref.Self), Content: content})
	}
	return quote, nil
}
