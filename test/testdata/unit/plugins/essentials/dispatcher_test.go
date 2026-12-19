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
	sub := &subscription{queues: []chan *bot.Message{q}, plugin: &Plugin{CommandsOnly: true, Args: []string{"/x"}}}
	d := Dispatcher{queues: []*subscription{sub}}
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

type dispatchHandler func(*bot.Message, bot.Session)

func (f dispatchHandler) ReceiveMessage(m *bot.Message, s bot.Session) { f(m, s) }

func dispatchTest(t *testing.T, plugins ...*Plugin) func(int64, int64) {
	t.Helper()
	previous := base.Config
	base.Config = &base.Configuration{}
	ctx, cancel := context.WithCancel(t.Context())
	d := StartDispatcher(bot.Session{Ctx: ctx}, plugins)
	t.Cleanup(func() { cancel(); d.Wait(); base.Config = previous })
	return func(group, seq int64) {
		d.Dispatch(ctx, &bot.Message{Scene: bot.Group, GroupID: group, UserID: 100, Seq: seq, Segments: []bot.Segment{bot.Text("hi")}})
	}
}

func expectSeq(t *testing.T, seen <-chan int64, want int64) {
	t.Helper()
	select {
	case got := <-seen:
		if got != want {
			t.Fatalf("got seq %d, want %d", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("blocked waiting for seq %d", want)
	}
}

func TestDispatcherParallelAndOrdered(t *testing.T) {
	for _, tc := range []struct {
		name         string
		groupOrdered bool
		workers      int
		want         int64
	}{
		{"parallel", false, 0, 2},
		{"group ordered", true, 0, 3},
		{"serial", false, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := make(chan int64, 3)
			release := make(chan struct{})
			handler := dispatchHandler(func(m *bot.Message, s bot.Session) {
				seen <- m.Seq
				if m.Seq == 1 {
					select {
					case <-release:
					case <-s.Ctx.Done():
					}
				}
			})
			dispatch := dispatchTest(t, &Plugin{Name: "test", Enabled: true, Handler: handler, GroupOrdered: tc.groupOrdered, Workers: tc.workers})
			dispatch(100, 1)
			expectSeq(t, seen, 1)
			dispatch(100, 2)
			if tc.groupOrdered {
				dispatch(101, 3)
			}
			if tc.workers == 1 {
				close(release)
			}
			expectSeq(t, seen, tc.want)
			if tc.workers != 1 {
				close(release)
			}
			if tc.groupOrdered {
				expectSeq(t, seen, 2)
			}
		})
	}
}

func TestDispatcherFullQueueIsolated(t *testing.T) {
	old := base.Config
	base.Config = &base.Configuration{}
	defer func() { base.Config = old }()
	slow := &subscription{plugin: &Plugin{Name: "slow"}, queues: []chan *bot.Message{make(chan *bot.Message, 1)}}
	fast := &subscription{plugin: &Plugin{Name: "fast"}, queues: []chan *bot.Message{make(chan *bot.Message, 1)}}
	d := Dispatcher{queues: []*subscription{slow, fast}}
	slow.queues[0] <- &bot.Message{Seq: 1}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	d.Dispatch(ctx, &bot.Message{Seq: 2, Segments: []bot.Segment{bot.Text("test")}})
	if ctx.Err() != nil || slow.skipped.Load() != 1 || len(fast.queues[0]) != 1 || (<-fast.queues[0]).Seq != 2 || (<-slow.queues[0]).Seq != 1 {
		t.Fatal("saturated plugin blocked other plugins or replaced pending work")
	}
}

func TestDispatcherBoundAndPanicRecovery(t *testing.T) {
	seen := make(chan int64, 3)
	release := make(chan struct{})
	p := &Plugin{Name: "bounded", Enabled: true, Workers: 2, Handler: dispatchHandler(func(m *bot.Message, s bot.Session) {
		seen <- m.Seq
		if m.Seq == 1 {
			select {
			case <-release:
				panic("test panic")
			case <-s.Ctx.Done():
			}
		}
		if m.Seq == 2 {
			<-s.Ctx.Done()
		}
	})}
	dispatch := dispatchTest(t, p)
	for seq := int64(1); seq <= 2; seq++ {
		dispatch(100, seq)
		expectSeq(t, seen, seq)
	}
	dispatch(100, 3)
	select {
	case <-seen:
		t.Fatal("worker limit exceeded")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	expectSeq(t, seen, 3)
}

func TestDispatcherGroupQueueBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	p := &Plugin{Enabled: true, GroupOrdered: true, Handler: dispatchHandler(func(*bot.Message, bot.Session) {})}
	d := StartDispatcher(bot.Session{Ctx: ctx}, []*Plugin{p})
	defer func() { cancel(); d.Wait() }()
	queues := d.queues[0].queues
	total := 0
	for _, q := range queues {
		total += cap(q)
	}
	if len(queues) != 6 || total != 128 {
		t.Fatalf("got %d queues with %d places", len(queues), total)
	}
}
