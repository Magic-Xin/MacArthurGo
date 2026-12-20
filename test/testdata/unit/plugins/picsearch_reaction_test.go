package plugins

import (
	"errors"
	"testing"

	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
)

func TestPicSearchReaction(t *testing.T) {
	if err := essentials.OpenDatabase(":memory:"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { essentials.CloseDatabase() })
	if err := essentials.CreateDB("picSearch", []string{"uid", "res", "created"}, []string{"TEXT PRIMARY KEY", "TEXT", "NUMERIC"}); err != nil {
		t.Fatal(err)
	}
	commands, err := compilePicCommands([]string{"/search"})
	if err != nil {
		t.Fatal(err)
	}
	p := &PicSearch{commands: commands, allowPrivate: true}
	const uri = "https://example.org/test.png"
	p.storeCachedResult("v2:"+essentials.GetImageKey(uri), [][]bot.Segment{{bot.Text("cached match")}}, false)
	for _, tc := range []struct {
		name               string
		scene              bot.Scene
		parts              []bot.Segment
		failure            error
		reactions, matches int
	}{
		{"multiple images", bot.Group, []bot.Segment{bot.Image(uri), bot.Image(uri)}, nil, 1, 2},
		{"quoted image", bot.Group, []bot.Segment{bot.Reply(42)}, nil, 1, 1},
		{"reaction rejected", bot.Group, []bot.Segment{bot.Image(uri)}, errors.New("rejected"), 1, 1},
		{"private", bot.Friend, []bot.Segment{bot.Image(uri)}, nil, 0, 1},
		{"no image", bot.Group, nil, nil, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &chatAPI{failure: tc.failure, source: bot.Message{Seq: 42, Segments: []bot.Segment{bot.Image(uri)}}}
			m := &bot.Message{Scene: tc.scene, UserID: 200, Seq: 300, Segments: append([]bot.Segment{bot.Text("/search")}, tc.parts...)}
			if tc.scene == bot.Group {
				m.GroupID = 100
			}
			m.Parse()
			p.ReceiveMessage(m, api.session(t))
			if len(api.reactions) != tc.reactions || tc.reactions == 1 && api.reactions[0] != m.Reference(m.Seq) {
				t.Fatalf("wrong reaction target or count: %v", api.reactions)
			}
			if tc.matches == 0 {
				if len(api.sent) != 0 {
					t.Fatal("unexpected response without images")
				}
				return
			}
			if len(api.sent) != 1 {
				t.Fatalf("expected only the result message, got %d", len(api.sent))
			}
			matches := 0
			for _, part := range api.sent[0] {
				if part.Text == "cached match" {
					matches++
				}
			}
			if matches != tc.matches {
				t.Fatalf("got %d matches, want %d", matches, tc.matches)
			}
		})
	}
}
