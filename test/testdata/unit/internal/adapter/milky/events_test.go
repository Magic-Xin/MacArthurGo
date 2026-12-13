package milky

import (
	"MacArthurGo/internal/bot"
	"context"
	"testing"
	"time"
)

func TestCancellationInterruptsReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c := New("http://[", "").Events(EventOptions{ReconnectMin: time.Hour, ReconnectMax: time.Hour, EventHandler: func(context.Context, *bot.Message) {}})
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("reconnect blocked shutdown")
	}
}
