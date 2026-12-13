package essentials

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"context"
	"testing"
	"time"
)

func TestDispatcherFiltersAndStopsUnderBackpressure(t *testing.T) {
	old := base.Config
	base.Config = &base.Configuration{Admin: 1, Debug: true, BannedList: []int64{3}}
	defer func() { base.Config = old }()
	q := make(chan *bot.Message, 1)
	d := Dispatcher{queues: []subscription{{queue: q, commandsOnly: true, commands: []string{"/x"}}}}
	dispatch := func(user int64, command string) {
		d.Dispatch(t.Context(), &bot.Message{UserID: user, Command: command, Segments: []bot.Segment{bot.Text("test")}})
	}
	dispatch(2, "/x")
	if len(q) != 0 {
		t.Fatal("debug filter")
	}
	base.Config.Debug = false
	dispatch(3, "/x")
	if len(q) != 0 {
		t.Fatal("banned user")
	}
	dispatch(2, "/other")
	if len(q) != 0 {
		t.Fatal("unrelated command enqueued")
	}
	dispatch(2, "/x")
	if len(q) != 1 {
		t.Fatal("command not dispatched")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.Dispatch(ctx, &bot.Message{UserID: 2, Command: "/x", Segments: []bot.Segment{bot.Text("next")}})
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked dispatch after cancellation")
	}
}
