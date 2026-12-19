package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"encoding/json"
	"log"
	"math/rand"
	"sync"
	"time"
)

const repeatTTL = 24 * time.Hour

type Repeat struct {
	mu                sync.Mutex
	lastPruned        time.Time
	Times             int64
	Probability       float64
	CommonProbability float64
	repeatMap         map[int64]repeatState
}

type repeatState struct {
	lastSeen time.Time
	digest   string
	count    int64
}

func registerRepeat() error {
	repeat := Repeat{
		Times:             base.Config.Plugins.Repeat.Times,
		Probability:       base.Config.Plugins.Repeat.Probability,
		CommonProbability: base.Config.Plugins.Repeat.CommonProbability,
	}
	plugin := &essentials.Plugin{
		GroupOrdered: true,
		Name:         "随机复读",
		Enabled:      base.Config.Plugins.Repeat.Enable,
		Handler:      &repeat,
	}
	return essentials.Register(plugin)
}

func (r *Repeat) ReceiveMessage(messageStruct *bot.Message, send bot.Session) {
	if messageStruct.Scene != "group" || messageStruct.Segments == nil ||
		messageStruct.GroupID == 0 || len(messageStruct.Segments) == 0 ||
		messageStruct.Command != "" {
		return
	}

	message := messageStruct.Segments

	if message[0].Type == "text" && message[0].Text == "[该接龙表情不支持查看，请使用QQ最新版本]" {
		return
	}

	for _, s := range message {
		if s.Type == bot.AppKind || s.Type == bot.ForwardKind || s.Type == bot.MarkdownKind {
			return
		}
	}
	msg, err := json.Marshal(message)
	if err != nil {
		log.Printf("Repeat json marshal error: %v", err)
		return
	}

	if r.shouldRepeat(messageStruct.GroupID, essentials.Md5(msg)) {
		send.Send(messageStruct, message...)
	}
}

func (r *Repeat) shouldRepeat(group int64, digest string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.repeatMap == nil {
		r.repeatMap = make(map[int64]repeatState)
	}
	now := time.Now()
	previous, ok := r.previous(group, now)
	state := repeatState{digest: digest, count: 1, lastSeen: now}
	if ok && previous.digest == digest {
		if previous.count >= r.Times && r.getRand(false) {
			r.repeatMap[group] = state
			return true
		}
		state.count = previous.count + 1
	}
	r.repeatMap[group] = state
	return ok && r.getRand(true)
}

func (r *Repeat) getRand(common bool) bool {
	if common {
		return r.CommonProbability > rand.Float64()
	}
	return r.Probability > rand.Float64()
}

// The caller holds mu. Sweep on traffic instead of running an idle timer.
func (r *Repeat) previous(group int64, now time.Time) (repeatState, bool) {
	if now.Sub(r.lastPruned) >= time.Hour {
		for id, state := range r.repeatMap {
			if now.Sub(state.lastSeen) >= repeatTTL {
				delete(r.repeatMap, id)
			}
		}
		r.lastPruned = now
	}
	state, ok := r.repeatMap[group]
	return state, ok && now.Sub(state.lastSeen) < repeatTTL
}
