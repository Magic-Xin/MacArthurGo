package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"fmt"
)

type OriginPic struct{}

func registerOriginPic() error {
	cfg := base.Config.Plugins.OriginPic
	return essentials.Register(&essentials.Plugin{CommandsOnly: true, Name: "原图", Enabled: cfg.Enable, Args: cfg.Args, Handler: &OriginPic{}})
}

func (*OriginPic) ReceiveMessage(m *bot.Message, send bot.Session) {
	if !essentials.CheckArgumentArray(m.Command, base.Config.Plugins.OriginPic.Args) {
		return
	}
	for _, part := range m.Args {
		if part.Type != bot.ReplyKind {
			continue
		}
		source, err := send.Lookup(m, part.Seq)
		if err != nil {
			send.Reply(m, bot.Text("获取引用消息失败，请稍后重试"))
			return
		}
		for _, s := range source.Segments {
			if s.Type == bot.ImageKind {
				send.Reply(m, bot.Text(fmt.Sprintf("已获取原图链接，请尽快保存:\n %s", s.URI)))
			}
		}
		return
	}
}
