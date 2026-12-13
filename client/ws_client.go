package client

import (
	"MacArthurGo/internal/adapter/milky"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"runtime"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	defaultQueueSize    = 256
	defaultReadLimit    = 8 << 20
	writeTimeout        = 10 * time.Second
	pongTimeout         = 60 * time.Second
	pingInterval        = 45 * time.Second
	minReconnectDelay   = time.Second
	maxReconnectDelay   = 30 * time.Second
	stableConnectionAge = time.Minute
)

type EventHandler func([]byte, chan<- []byte) error

type Options struct {
	Address      string
	AuthToken    string
	QueueSize    int
	Workers      int
	EventHandler EventHandler
	OnConnected  func()
	Dialer       *websocket.Dialer
	ReconnectMin time.Duration
	ReconnectMax time.Duration
}

// Client owns a persistent inbound worker pool and outbound queue. Individual
// WebSocket connections can be replaced without changing the channel plugins
// use to send actions.
type Client struct {
	api          *milky.Client
	address      string
	authToken    string
	dialer       *websocket.Dialer
	handler      EventHandler
	onConnected  func()
	workers      int
	reconnectMin time.Duration
	reconnectMax time.Duration
	outbound     chan []byte
	events       chan []byte
	results      chan []byte
}

func New(options Options) *Client {
	queueSize := options.QueueSize
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	workers := options.Workers
	if workers <= 0 {
		workers = max(4, runtime.GOMAXPROCS(0))
	}
	handler := options.EventHandler
	if handler == nil {
		handler = MessageFactory
	}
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
	api := milky.New(options.Address, options.AuthToken)
	return &Client{
		api:          api,
		onConnected:  options.OnConnected,
		address:      api.EventURL(),
		authToken:    options.AuthToken,
		dialer:       dialer,
		handler:      handler,
		workers:      workers,
		reconnectMin: reconnectMin,
		reconnectMax: reconnectMax,
		outbound:     make(chan []byte, queueSize),
		events:       make(chan []byte, queueSize),
		results:      make(chan []byte, queueSize),
	}
}

func (c *Client) Sender() chan<- []byte {
	return c.outbound
}

// Run maintains the WebSocket connection until ctx is canceled. Disconnects
// are retried with bounded exponential backoff.
func (c *Client) Run(ctx context.Context) error {
	if c.address == "" {
		return errors.New("websocket address is empty")
	}

	workerCtx, cancelWorkers := context.WithCancel(ctx)
	workersDone := c.startWorkers(workerCtx)
	actionsDone := make(chan struct{})
	go func() { defer close(actionsDone); c.runActions(workerCtx) }()
	defer func() {
		cancelWorkers()
		<-actionsDone
		timer := time.NewTimer(writeTimeout)
		defer timer.Stop()
		for {
			select {
			case <-workersDone:
				return
			case <-c.outbound:
				// A callback may be sending while the HTTP worker has stopped.
				// Drain queued actions so it can release its plugin lock.
			case <-timer.C:
				log.Printf("Timed out waiting for event workers to stop")
				return
			}
		}
	}()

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

func (c *Client) startWorkers(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	var wg sync.WaitGroup
	consume := func(queue <-chan []byte) {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case event := <-queue:
				if err := c.handler(event, c.outbound); err != nil {
					log.Printf("Handle plugin event: %v", err)
				}
			}
		}
	}
	wg.Add(c.workers + 1)
	for range c.workers {
		go consume(c.events)
	}
	// Reserve capacity for HTTP results even during an event burst.
	go consume(c.results)
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

func (c *Client) runConnection(ctx context.Context) error {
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

func (c *Client) readPump(ctx context.Context, conn *websocket.Conn) error {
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
		self, m, err := milky.DecodeEvent(message)
		if err != nil {
			log.Printf("Invalid Milky event: %v", err)
			continue
		}
		if m == nil {
			continue
		}
		message, err = json.Marshal(pluginMessage(self, *m))
		if err != nil {
			return err
		}
		select {
		case c.events <- message:
		case <-ctx.Done():
			return nil
		}
	}
}

func (c *Client) pingPump(ctx context.Context, conn *websocket.Conn) error {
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
