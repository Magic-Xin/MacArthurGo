package milky

import (
	"MacArthurGo/internal/bot"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

const (
	defaultReadLimit    = 8 << 20
	writeTimeout        = 10 * time.Second
	pongTimeout         = 60 * time.Second
	pingInterval        = 45 * time.Second
	minReconnectDelay   = time.Second
	maxReconnectDelay   = 30 * time.Second
	stableConnectionAge = time.Minute
)

type EventOptions struct {
	Dialer                     *websocket.Dialer
	ReconnectMin, ReconnectMax time.Duration
	OnConnected                func()
	EventHandler               func(context.Context, *bot.Message)
}

type EventStream struct {
	address, authToken         string
	dialer                     *websocket.Dialer
	reconnectMin, reconnectMax time.Duration
	onConnected                func()
	handler                    func(context.Context, *bot.Message)
}

func (api *Client) Events(options EventOptions) *EventStream {
	dialer := options.Dialer
	if dialer == nil {
		clone := *websocket.DefaultDialer
		dialer = &clone
	}
	reconnectMin := options.ReconnectMin
	if reconnectMin <= 0 {
		reconnectMin = minReconnectDelay
	}
	reconnectMax := options.ReconnectMax
	if reconnectMax < reconnectMin {
		reconnectMax = maxReconnectDelay
	}
	return &EventStream{
		address:      api.EventURL(),
		onConnected:  options.OnConnected,
		authToken:    api.token,
		dialer:       dialer,
		handler:      options.EventHandler,
		reconnectMin: reconnectMin,
		reconnectMax: reconnectMax,
	}
}

// Run maintains the WebSocket connection until ctx is canceled. Disconnects
// are retried with bounded exponential backoff.
func (c *EventStream) Run(ctx context.Context) error {
	if c.address == "" {
		return errors.New("websocket address is empty")
	}

	if c.handler == nil {
		return errors.New("missing event handler")
	}

	delay := c.reconnectMin
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		connectedAt := time.Now()
		err := c.runConnection(ctx)
		if ctx.Err() != nil {
			return nil
		}
		log.Printf("WebSocket disconnected: %v", err)
		if time.Since(connectedAt) >= stableConnectionAge {
			delay = c.reconnectMin
		}
		log.Printf("Reconnecting in %s", delay)
		if !waitContext(ctx, delay) {
			return nil
		}
		delay = min(delay*2, c.reconnectMax)
	}
}

func (c *EventStream) runConnection(ctx context.Context) error {
	header := make(http.Header)
	if c.authToken != "" {
		header.Set("Authorization", "Bearer "+c.authToken)
	}
	conn, response, err := c.dialer.DialContext(ctx, c.address, header)
	if err != nil {
		if response != nil {
			return fmt.Errorf("dial websocket (%s): %w", response.Status, err)
		}
		return fmt.Errorf("dial websocket: %w", err)
	}
	defer conn.Close()
	log.Printf("WebSocket connected to %s", c.address)
	if c.onConnected != nil {
		c.onConnected()
	}

	connectionCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errorsCh := make(chan error, 2)
	go func() { errorsCh <- c.readPump(connectionCtx, conn) }()
	go func() { errorsCh <- c.pingPump(connectionCtx, conn) }()

	select {
	case <-ctx.Done():
		cancel()
		_ = conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, "shutdown"),
			time.Now().Add(writeTimeout),
		)
		return nil
	case err := <-errorsCh:
		cancel()
		return err
	}
}

func (c *EventStream) readPump(ctx context.Context, conn *websocket.Conn) error {
	conn.SetReadLimit(defaultReadLimit)
	_ = conn.SetReadDeadline(time.Now().Add(pongTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(pongTimeout))
	})

	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil || websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				return nil
			}
			return fmt.Errorf("read websocket: %w", err)
		}
		m, err := DecodeEvent(message)
		if err != nil {
			log.Printf("Invalid Milky event: %v", err)
			continue
		}
		if m == nil {
			continue
		}
		c.handler(ctx, m)
	}
}

func (c *EventStream) pingPump(ctx context.Context, conn *websocket.Conn) error {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				return fmt.Errorf("ping websocket: %w", err)
			}
		}
	}
}

func waitContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
