package essentials

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"fmt"
	"strconv"
)

type Ban struct{}

var BanList Ban

func registerBan() error {
	BanList = Ban{}
	plugin := &Plugin{
		Workers:      1,
		CommandsOnly: true,
		Name:         "ban",
		Enabled:      true,
		Args:         []string{"/ban", "/unban", "/ban-list"},
		Handler:      &BanList,
	}
	return Register(plugin)
}

func (b *Ban) ReceiveMessage(messageStruct *bot.Message, send bot.Session) {
	if messageStruct.UserID != base.Config.Admin || !CheckArgumentArray(messageStruct.Command, []string{"/ban", "/unban", "/ban-list"}) {
		return
	}

	if messageStruct.Command == "/ban-list" {
		message := "被封禁的用户有：\n"
		base.Config.Mutex.RLock()
		for _, v := range base.Config.BannedList {
			message += strconv.FormatInt(v, 10) + "\n"
		}
		base.Config.Mutex.RUnlock()
		send.Reply(messageStruct, bot.Text(message))
		return
	} else {
		var (
			target int64
			err    error
		)

		for _, m := range messageStruct.Args {
			if m.Type == "mention" {
				target, err = m.UserID, nil
			}
			if m.Type == "text" && target == 0 {
				target, err = strconv.ParseInt(m.Text, 10, 64)
			}
		}
		if err != nil {
			send.Reply(messageStruct, bot.Text("参数错误, 无法解析目标 qq 号"))
			return
		}
		if target <= 0 {
			send.Reply(messageStruct, bot.Text("参数错误, 请指定目标 qq 号"))
			return
		}
		if target == base.Config.Admin {
			send.Reply(messageStruct, bot.Text("无法封禁管理员"))
			return
		}

		enabled := messageStruct.Command == "/ban"
		if b.IsBanned(target) == enabled {
			text := "该用户未被封禁"
			if enabled {
				text = "该用户已被封禁，请勿重复封禁"
			}
			send.Reply(messageStruct, bot.Text(text))
			return
		}
		if err := base.Config.SetBanned(target, enabled); err != nil {
			send.Reply(messageStruct, bot.Text("保存配置失败，封禁列表未更改"))
			return
		}
		verb := "解封"
		if enabled {
			verb = "封禁"
		}
		send.Reply(messageStruct, bot.Text(fmt.Sprintf("已%s用户: %v", verb, target)))
	}
}

func (*Ban) IsBanned(qq int64) bool {
	if qq == base.Config.Admin {
		return false
	}

	base.Config.Mutex.RLock()
	defer base.Config.Mutex.RUnlock()

	for _, v := range base.Config.BannedList {
		if v == qq {
			return true
		}
	}

	return false
}
