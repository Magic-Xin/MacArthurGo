package plugins

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
)

type parallelChatAPI struct {
	bot.API
	reactions chan bot.Ref
	answers   chan chatAnswer
}

type chatAnswer struct {
	group int64
	text  string
}

func (api *parallelChatAPI) React(_ context.Context, group, seq int64, emoji rune) error {
	if emoji != '👀' {
		panic("wrong reaction")
	}
	api.reactions <- bot.Ref{Peer: group, Seq: seq, Scene: bot.Group}
	return nil
}

func (api *parallelChatAPI) Send(_ context.Context, target bot.Target, parts []bot.Segment) (bot.Receipt, error) {
	api.answers <- chatAnswer{target.GroupID, parts[len(parts)-1].Text}
	return bot.Receipt{}, nil
}

func awaitChatEvent[T any](t *testing.T, events <-chan T) T {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(2 * time.Second):
		t.Fatal("ChatAI blocked while another request was running")
		var zero T
		return zero
	}
}

func chatQuestion(group, user int64, prompt string) *bot.Message {
	m := &bot.Message{Scene: bot.Group, GroupID: group, UserID: user, Seq: user + 100, Segments: []bot.Segment{bot.Text("/gr " + prompt)}}
	m.Parse()
	return m
}

func TestChatAIParallelQuestions(t *testing.T) {
	for _, tc := range []struct {
		name        string
		secondGroup int64
	}{{"different groups", 101}, {"same group", 100}} {
		t.Run(tc.name, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			c := grokTestPlugin(t, func(req *http.Request) (*http.Response, error) {
				payload, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				if strings.Contains(string(payload), "slow") {
					close(started)
					select {
					case <-release:
					case <-req.Context().Done():
						return nil, req.Context().Err()
					}
					return grokTestResponse(200, strings.ReplaceAll(grokAnswer, "hello", "slow")), nil
				}
				return grokTestResponse(200, grokAnswer), nil
			})
			p := &essentials.Plugin{Enabled: true, Handler: c, Name: "chatAI"}
			ctx, cancel := context.WithCancel(t.Context())
			api := &parallelChatAPI{reactions: make(chan bot.Ref, 4), answers: make(chan chatAnswer, 4)}
			session := bot.Session{Ctx: ctx, API: api}
			d := essentials.StartDispatcher(session, []*essentials.Plugin{p})
			t.Cleanup(func() { cancel(); d.Wait() })
			d.Dispatch(ctx, chatQuestion(100, 200, "slow"))
			awaitChatEvent(t, started)
			if got := awaitChatEvent(t, api.reactions); got.Peer != 100 || got.Seq != 300 {
				t.Fatal(got)
			}
			d.Dispatch(ctx, chatQuestion(tc.secondGroup, 201, "fast"))
			if got := awaitChatEvent(t, api.reactions); got.Peer != tc.secondGroup || got.Seq != 301 {
				t.Fatal(got)
			}
			if got := awaitChatEvent(t, api.answers); got.group != tc.secondGroup || !strings.Contains(got.text, "hello world") {
				t.Fatal(got)
			}
			close(release)
			if got := awaitChatEvent(t, api.answers); got.group != 100 || !strings.Contains(got.text, "slow world") {
				t.Fatal(got)
			}
		})
	}
}

func TestChatAICapacityAndShutdown(t *testing.T) {
	const maxChatJobs = 6
	started := make(chan struct{}, maxChatJobs+1)
	release := make(chan struct{}, maxChatJobs)
	c := grokTestPlugin(t, func(req *http.Request) (*http.Response, error) {
		started <- struct{}{}
		select {
		case <-release:
			return grokTestResponse(200, grokAnswer), nil
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	api := &parallelChatAPI{reactions: make(chan bot.Ref, maxChatJobs+2), answers: make(chan chatAnswer, maxChatJobs+2)}
	session := bot.Session{Ctx: ctx, API: api}

	for i := range maxChatJobs {
		group := int64(i + 100)
		base.Config.Plugins.ChatAI.GroupWhitelist = append(base.Config.Plugins.ChatAI.GroupWhitelist, group)
	}
	p := &essentials.Plugin{Enabled: true, Handler: c, Name: "chatAI"}
	d := essentials.StartDispatcher(session, []*essentials.Plugin{p})
	defer func() { cancel(); d.Wait() }()
	for i := range maxChatJobs {
		d.Dispatch(ctx, chatQuestion(int64(i+100), int64(i+300), "hold"))
		awaitChatEvent(t, started)
		awaitChatEvent(t, api.reactions)
	}
	retry := chatQuestion(999, 201, "retry")
	d.Dispatch(ctx, retry)
	if got := awaitChatEvent(t, api.answers); got.group != 999 || !strings.Contains(got.text, "已满") || len(api.reactions) != 0 {
		t.Fatal(got)
	}
	for range maxChatJobs {
		release <- struct{}{}
	}

	for range maxChatJobs {
		awaitChatEvent(t, api.answers)
	}
	// The busy response did not charge RPM. A duplicate now hits the user limit.
	d.Dispatch(ctx, retry)
	awaitChatEvent(t, started)
	if got := awaitChatEvent(t, api.reactions); got.Peer != 999 {
		t.Fatal(got)
	}
	d.Dispatch(ctx, retry)
	if got := awaitChatEvent(t, api.answers); !strings.Contains(got.text, "个人 RPM") || len(api.reactions) != 0 {
		t.Fatal(got)
	}
	cancel()
	d.Wait()
	if len(api.answers) != 0 {
		t.Fatal("leaked slot or late reply after cancellation")
	}
}
