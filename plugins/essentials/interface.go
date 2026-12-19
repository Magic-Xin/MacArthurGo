package essentials

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

// Handler is the event-facing portion of a plugin. Optional background work
// belongs in Starter so it can share the application's cancellation context.
type Handler interface {
	ReceiveMessage(*bot.Message, bot.Session)
}

// A PreparedHandler checks permissions and updates quotas in arrival order.
// It may reply immediately and return nil, or return work for a free slot.
// When full, only the synchronous part runs (e.g. admin commands).
type PreparedHandler interface {
	PrepareMessage(*bot.Message, bot.Session, bool) func()
}

type Starter interface {
	Start(bot.Session)
}

// Background runs alongside the message worker and exits on cancellation.
type Background interface{ Run(bot.Session) }

type Stopper interface {
	Stop() error
}

type Plugin struct {
	Name         string
	Enabled      bool
	Args         []string
	CommandsOnly bool
	Handler      Handler

	// A single worker preserves arrival order. GroupOrdered uses one FIFO per
	// shard so messages for the same group always reach the same worker.
	Workers      int
	GroupOrdered bool

	mu sync.RWMutex
}

var registry = struct {
	sync.RWMutex
	plugins []*Plugin
	names   map[string]struct{}
}{names: make(map[string]struct{})}

// Register adds a plugin to the process-wide registry. Registration is
// explicit and duplicate names are rejected to keep startup deterministic.
func Register(plugin *Plugin) error {
	if plugin == nil {
		return errors.New("plugin is nil")
	}
	if plugin.Name == "" {
		return errors.New("plugin name is required")
	}
	if plugin.Handler == nil {
		return fmt.Errorf("plugin %q has no handler", plugin.Name)
	}

	registry.Lock()
	defer registry.Unlock()
	if _, exists := registry.names[plugin.Name]; exists {
		return fmt.Errorf("plugin %q is already registered", plugin.Name)
	}
	registry.names[plugin.Name] = struct{}{}
	registry.plugins = append(registry.plugins, plugin)
	return nil
}

// Plugins returns a stable snapshot so dispatch does not hold the registry
// lock while plugin code runs.
func Plugins() []*Plugin {
	registry.RLock()
	defer registry.RUnlock()
	return append([]*Plugin(nil), registry.plugins...)
}

func PluginCount() int {
	registry.RLock()
	defer registry.RUnlock()
	return len(registry.plugins)
}

const (
	defaultWorkers  = 6
	pluginQueueSize = 128
)

type subscription struct {
	plugin  *Plugin
	queues  []chan *bot.Message
	skipped atomic.Uint64
}

type Dispatcher struct {
	queues []*subscription
	wg     sync.WaitGroup
}

func StartPlugins(session bot.Session) *Dispatcher {
	return StartDispatcher(session, Plugins())
}

// StartDispatcher starts the given plugins. Cancel the session and call Wait
// before releasing plugin-owned resources.
func StartDispatcher(session bot.Session, plugins []*Plugin) *Dispatcher {
	d := &Dispatcher{}
	for _, plugin := range plugins {
		if !plugin.Enabled {
			continue
		}
		if starter, ok := plugin.Handler.(Starter); ok {
			func() { defer recoverPlugin(plugin.Name, "start"); starter.Start(session) }()
		}
		if worker, ok := plugin.Handler.(Background); ok {
			d.wg.Go(func() { defer recoverPlugin(plugin.Name, "background"); worker.Run(session) })
		}
		workers := plugin.Workers
		if workers <= 0 {
			workers = defaultWorkers
		}
		handle := plugin.HandleMessage
		if prepared, ok := plugin.Handler.(PreparedHandler); ok {
			handle = d.prepareHandler(plugin.Name, prepared, workers)
			workers = 1
		}
		count := 1
		if plugin.GroupOrdered {
			count = workers
		}
		sub := &subscription{plugin: plugin, queues: make([]chan *bot.Message, count)}
		for i := range sub.queues {
			size := pluginQueueSize / count
			if i < pluginQueueSize%count {
				size++
			}
			sub.queues[i] = make(chan *bot.Message, max(1, size))
		}
		d.queues = append(d.queues, sub)
		for i := range workers {
			queue := sub.queues[i%count]
			d.wg.Go(func() {
				for {
					select {
					case <-session.Ctx.Done():
						return
					case m := <-queue:
						if session.Ctx.Err() != nil {
							return
						}
						handle(m, session)
					}
				}
			})
		}
	}
	return d
}

// One worker admits jobs in sequence. Running jobs can only release slots.
func (d *Dispatcher) prepareHandler(name string, h PreparedHandler, limit int) func(*bot.Message, bot.Session) {
	slots := make(chan struct{}, limit)
	return func(m *bot.Message, s bot.Session) {
		defer recoverPlugin(name, "prepare")
		full := len(slots) == cap(slots)
		job := h.PrepareMessage(m, s, full)
		if job == nil || full || s.Ctx.Err() != nil {
			return
		}
		slots <- struct{}{}
		d.wg.Go(func() {
			defer func() { <-slots }()
			defer recoverPlugin(name, "job")
			job()
		})
	}
}

func (d *Dispatcher) Dispatch(ctx context.Context, m *bot.Message) {
	if ctx.Err() != nil || m == nil || len(m.Segments) == 0 || BanList.IsBanned(m.UserID) || base.Config.Debug && m.UserID != base.Config.Admin {
		return
	}
	peer := m.GroupID
	if m.Scene == bot.Friend {
		peer = m.UserID
	}
	for _, sub := range d.queues {
		p := sub.plugin
		if p.CommandsOnly && !CheckArgumentArray(m.Command, p.Args) {
			continue
		}
		queue := sub.queues[uint64(peer)%uint64(len(sub.queues))]
		select {
		case queue <- m:
		case <-ctx.Done():
			return
		default:
			// A saturated plugin must not stall the WebSocket or other plugins.
			// Log at powers of two to avoid turning bursts into a log flood.
			if n := sub.skipped.Add(1); n&(n-1) == 0 {
				log.Printf("Plugin %q queue full, skipped %d messages since startup", p.Name, n)
			}
		}
	}
}

func (d *Dispatcher) Wait() { d.wg.Wait() }

// StopPlugins waits for active callbacks and releases plugin-owned resources.
func StopPlugins() {
	plugins := Plugins()
	for index := len(plugins) - 1; index >= 0; index-- {
		plugin := plugins[index]
		if plugin == nil || !plugin.Enabled {
			continue
		}
		stopper, ok := plugin.Handler.(Stopper)
		if !ok {
			continue
		}
		plugin.mu.Lock()
		func() {
			defer recoverPlugin(plugin.Name, "stop")
			if err := stopper.Stop(); err != nil {
				log.Printf("Stop plugin %q: %v", plugin.Name, err)
			}
		}()
		plugin.mu.Unlock()
	}
}

func (p *Plugin) HandleMessage(message *bot.Message, send bot.Session) {
	if p == nil || !p.Enabled {
		return
	}
	if p.Workers == 1 {
		p.mu.Lock()
		defer p.mu.Unlock()
	} else {
		p.mu.RLock()
		defer p.mu.RUnlock()
	}
	defer recoverPlugin(p.Name, "message")
	p.Handler.ReceiveMessage(message, send)
}

func recoverPlugin(name, operation string) {
	if recovered := recover(); recovered != nil {
		log.Printf("Plugin %q panic during %s: %v\n%s", name, operation, recovered, debug.Stack())
	}
}
