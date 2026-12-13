package client

import (
	"MacArthurGo/base"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/structs"
	"MacArthurGo/structs/cqcode"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// MessageFactory dispatches normalized messages and local HTTP results to plugins.
func MessageFactory(msg []byte, send chan<- []byte) error {
	var event structs.MessageStruct
	if err := json.Unmarshal(msg, &event); err != nil {
		return fmt.Errorf("decode plugin event: %w", err)
	}

	plugins := essentials.Plugins()
	if isMessageEvent(&event) && !essentials.BanList.IsBanned(event.UserId) && (!base.Config.Debug || event.UserId == base.Config.Admin) {
		event.CleanMessage, event.Command = CleanMessage(event.Message)
		dispatchPlugins(plugins, func(plugin *essentials.Plugin) {
			plugin.HandleMessage(&event, send)
		})
	}

	if event.Echo != "" {
		echo, err := decodeEcho(msg)
		if err != nil {
			return err
		}
		dispatchPlugins(plugins, func(plugin *essentials.Plugin) {
			plugin.HandleEcho(echo, send)
		})
	}
	return nil
}

// The status text of an action result must never trigger a chat command.
func isMessageEvent(event *structs.MessageStruct) bool {
	if event == nil || event.Message == nil {
		return false
	}
	if event.PostType == "message" {
		return true
	}
	return event.PostType == "" && (event.MessageType == "private" || event.MessageType == "group")
}

func dispatchPlugins(plugins []*essentials.Plugin, handle func(*essentials.Plugin)) {
	var group sync.WaitGroup
	for _, plugin := range plugins {
		if plugin == nil || !plugin.Enabled {
			continue
		}
		group.Add(1)
		go func(plugin *essentials.Plugin) {
			defer group.Done()
			handle(plugin)
		}(plugin)
	}
	group.Wait()
}

func decodeEcho(msg []byte) (*structs.EchoMessageStruct, error) {
	var echo structs.EchoMessageStruct
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(msg, &envelope); err != nil {
		return nil, fmt.Errorf("decode plugin result: %w", err)
	}
	if err := json.Unmarshal(msg, &echo); err == nil {
		echo.RawData = envelope.Data
		return &echo, nil
	}

	var array structs.EchoMessageArrayStruct
	if err := json.Unmarshal(msg, &array); err != nil {
		return nil, fmt.Errorf("decode plugin result: %w", err)
	}
	echo.DataArray = array.Data
	echo.Echo = array.Echo
	echo.Status = array.Status
	echo.RawData = envelope.Data
	return &echo, nil
}

// CleanMessage extracts the leading slash command while preserving all other
// message segments. The input is not mutated.
func CleanMessage(message []cqcode.ArrayMessage) ([]cqcode.ArrayMessage, string) {
	cleaned := make([]cqcode.ArrayMessage, 0, len(message))
	var command string
	for _, segment := range message {
		if segment.Type != "text" || command != "" {
			cleaned = append(cleaned, segment)
			continue
		}

		text, ok := segment.Data["text"].(string)
		if !ok {
			cleaned = append(cleaned, segment)
			continue
		}
		words := strings.Fields(text)
		if len(words) == 0 || !strings.HasPrefix(words[0], "/") {
			cleaned = append(cleaned, segment)
			continue
		}

		command = words[0]
		data := make(map[string]any, len(segment.Data))
		for key, value := range segment.Data {
			data[key] = value
		}
		data["text"] = strings.Join(words[1:], " ")
		cleaned = append(cleaned, cqcode.ArrayMessage{Type: segment.Type, Data: data})
	}
	return cleaned, command
}
