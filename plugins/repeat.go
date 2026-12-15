package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"encoding/json"
	"log"
	"math/rand"
)

type Repeat struct {
	Times             int64
	Probability       float64
	CommonProbability float64
	repeatMap         map[int64]repeatState
}

type repeatState struct {
	digest string
	count  int64
}

func registerRepeat() error {
	repeat := Repeat{
		Times:             base.Config.Plugins.Repeat.Times,
		Probability:       base.Config.Plugins.Repeat.Probability,
		CommonProbability: base.Config.Plugins.Repeat.CommonProbability,
	}
	plugin := &essentials.Plugin{
		Name:    "随机复读",
		Enabled: base.Config.Plugins.Repeat.Enable,
		Handler: &repeat,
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

	if r.repeatMap == nil {
		r.repeatMap = make(map[int64]repeatState)
	}
	group := messageStruct.GroupID
	digest := essentials.Md5(msg)
	previous, ok := r.repeatMap[group]
	state := repeatState{digest: digest, count: 1}
	if ok && previous.digest == digest {
		if previous.count >= r.Times && r.getRand(false) {
			r.repeatMap[group] = state
			send.Send(messageStruct, message...)
			return
		}
		state.count = previous.count + 1
	}
	r.repeatMap[group] = state
	if !ok {
		return
	}

	if r.getRand(true) {
		send.Send(messageStruct, message...)
	}
}

func (r *Repeat) getRand(common bool) bool {
	if common {
		return r.CommonProbability > rand.Float64()
	}
	return r.Probability > rand.Float64()
}
