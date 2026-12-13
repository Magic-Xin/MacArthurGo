package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"fmt"
	"math/rand"
	"strconv"
	"time"
)

type Roll struct{}

func registerRoll() error {
	plugin := &essentials.Plugin{CommandsOnly: true,
		Name:    "随机",
		Enabled: base.Config.Plugins.Roll.Enable,
		Args:    base.Config.Plugins.Roll.Args,
		Handler: &Roll{},
	}
	return essentials.Register(plugin)
}

func (r *Roll) ReceiveMessage(messageStruct *bot.Message, send bot.Session) {
	if !essentials.CheckArgumentArray(messageStruct.Command, base.Config.Plugins.Roll.Args) {
		return
	}

	words := essentials.SplitArgument(messageStruct.Segments)
	var result string
	if len(words) == 1 {
		result = r.getRoll(-1)
	} else if len(words) == 2 {
		n, err := strconv.Atoi((words)[1])
		if err != nil {
			result = r.getRoll(-1)
		} else {
			result = r.getRoll(n)
		}
	} else {
		result = r.getRollContent((words)[1:])
	}

	if result != "" {
		send.Reply(messageStruct, bot.Text(result))
	}
}

func (*Roll) getRoll(n int) string {
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	if n < 1 {
		return fmt.Sprintf("生成 [0-9] 随机值：%d", r.Intn(10))
	}
	return fmt.Sprintf("生成 [0-%d] 随机值：%d", n, r.Intn(n))
}

func (*Roll) getRollContent(content []string) string {
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	return fmt.Sprintf("随机结果为：%s", content[r.Intn(len(content))])
}
