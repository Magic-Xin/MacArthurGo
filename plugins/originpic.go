package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

type OriginPic struct{}

func registerOriginPic() error {
	originPic := OriginPic{}
	plugin := &essentials.Plugin{
		Name:    "原图",
		Enabled: base.Config.Plugins.OriginPic.Enable,
		Args:    base.Config.Plugins.OriginPic.Args,
		Handler: &originPic,
	}
	return essentials.Register(plugin)
}

func (*OriginPic) ReceiveMessage(messageStruct *structs.MessageStruct, send chan<- []byte) {
	if !essentials.CheckArgumentArray(messageStruct.Command, base.Config.Plugins.OriginPic.Args) {
		return
	}

	message := messageStruct.Message
	if message == nil {
		return
	}

	for _, m := range message {
		if m.Type == "reply" {

			value := essentials.EchoCache{Value: *messageStruct, Time: time.Now().Unix()}
			key := fmt.Sprintf("originPic:%d:%d:%d:%d", messageStruct.SelfId, messageStruct.GroupId, messageStruct.UserId, messageStruct.MessageId)
			essentials.SetCache(key, value)
			idStr := m.Data["id"].(string)
			id, err := strconv.ParseInt(idStr, 10, 64)
			if err != nil {
				log.Printf("Failed to convert id to int64: %v", err)
				continue
			}
			send <- essentials.SendAction("get_msg", structs.GetMsg{Id: id, GroupID: messageStruct.GroupId, UserID: messageStruct.UserId}, "originPic|"+key)
		}
	}
}

func (o *OriginPic) ReceiveEcho(echoMessageStruct *structs.EchoMessageStruct, send chan<- []byte) {
	if echoMessageStruct.Status != "ok" {
		return
	}

	echo := echoMessageStruct.Echo
	split := strings.Split(echo, "|")
	if len(split) < 2 {
		return
	}

	if split[0] == "originPic" {
		contexts := echoMessageStruct.Data
		message := contexts.Message
		if message == nil {
			return
		}

		value, ok := essentials.TakeCache(split[1])
		if !ok {
			log.Println("Origin picture cache not found")
			return
		}
		messageStruct := value.Value

		for _, m := range message {
			if m.Type == "image" {
				msg := fmt.Sprintf("已获取原图链接，请尽快保存:\n %s", m.Data["url"])
				send <- essentials.SendMsg(&messageStruct, msg, nil, false, true, "")
			}
		}
	}
}
