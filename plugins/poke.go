package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"log"
	"strconv"
)

type Poke struct{}

func registerPoke() error {
	plugin := &essentials.Plugin{CommandsOnly: true,
		Name:    "戳一戳",
		Enabled: base.Config.Plugins.Poke.Enable,
		Args:    base.Config.Plugins.Poke.Args,
		Handler: &Poke{},
	}
	return essentials.Register(plugin)
}

func (*Poke) ReceiveMessage(messageStruct *bot.Message, send bot.Session) {
	if !essentials.CheckArgumentArray(messageStruct.Command, base.Config.Plugins.Poke.Args) {
		return
	}

	var uid int64

	for _, m := range messageStruct.Args {
		if m.Type == "mention" {
			uid = m.UserID
		}
		if m.Type == "text" && uid == 0 {
			uid, _ = strconv.ParseInt(m.Text, 10, 64)
		}
	}
	if uid <= 0 {
		uid = messageStruct.UserID
	}
	if err := send.API.Nudge(send.Ctx, messageStruct.GroupID, uid); err != nil {
		log.Printf("Nudge: %v", err)
	}
}
