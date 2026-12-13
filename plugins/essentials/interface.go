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
)

// Handler is the event-facing portion of a plugin. Optional background work
// belongs in Starter so it can share the application's cancellation context.
type Handler interface {
	ReceiveMessage(*bot.Message, bot.Session)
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

	mu sync.Mutex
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

// Each plugin consumes its own bounded FIFO. A slow HTTP query cannot hold
// another plugin's lock. Backpressure only begins when a queue fills.
type subscription struct {
	queue        chan *bot.Message
	commands     []string
	commandsOnly bool
}

type Dispatcher struct {
	queues []subscription
	wg     sync.WaitGroup
}

func StartPlugins(session bot.Session) *Dispatcher {
	d := &Dispatcher{}
	for _, plugin := range Plugins() {
		if !plugin.Enabled {
			continue
		}
		if starter, ok := plugin.Handler.(Starter); ok {
			func() { defer recoverPlugin(plugin.Name, "start"); starter.Start(session) }()
		}
		if worker, ok := plugin.Handler.(Background); ok {
			d.wg.Go(func() { defer recoverPlugin(plugin.Name, "background"); worker.Run(session) })
		}
		queue := make(chan *bot.Message, 128)
		d.queues = append(d.queues, subscription{queue: queue, commands: plugin.Args, commandsOnly: plugin.CommandsOnly})
		d.wg.Go(func() {
			for {
				select {
				case <-session.Ctx.Done():
					return
				case m := <-queue:
					if session.Ctx.Err() != nil {
						return
					}
					plugin.HandleMessage(m, session)
				}
			}
		})
	}
	return d
}

func (d *Dispatcher) Dispatch(ctx context.Context, m *bot.Message) {
	if m == nil || len(m.Segments) == 0 || BanList.IsBanned(m.UserID) || base.Config.Debug && m.UserID != base.Config.Admin {
		return
	}
	for _, sub := range d.queues {
		if sub.commandsOnly && !CheckArgumentArray(m.Command, sub.commands) {
			continue
		}
		select {
		case sub.queue <- m:
		case <-ctx.Done():
			return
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
	p.mu.Lock()
	defer p.mu.Unlock()
	defer recoverPlugin(p.Name, "message")
	p.Handler.ReceiveMessage(message, send)
}

func recoverPlugin(name, operation string) {
	if recovered := recover(); recovered != nil {
		log.Printf("Plugin %q panic during %s: %v\n%s", name, operation, recovered, debug.Stack())
	}
}
