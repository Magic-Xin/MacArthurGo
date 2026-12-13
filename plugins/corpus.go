package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type Corpus struct {
	rules []Rules
}

type Rules struct {
	Pattern *regexp.Regexp
	IsReply bool
	IsAt    bool
	Scene   string
	Users   []int64
	Groups  []int64
	Message []bot.Segment
}

func registerCorpus() error {
	var rules []Rules
	for _, v := range base.Config.Plugins.Corpus.Rules {
		pattern, err := regexp.Compile(v.Regexp)
		if err != nil {
			return fmt.Errorf("compile corpus rule %q: %w", v.Regexp, err)
		}
		rule := Rules{
			Pattern: pattern,
			IsReply: v.IsReply,
			IsAt:    v.IsAt,
			Scene:   v.Scene,
			Users:   v.Users,
			Groups:  v.Groups,
		}

		if v.Reply != "" {
			rule.Message = append(rule.Message, bot.Text(v.Reply))
		}
		rule.Message = append(rule.Message, v.Segments...)
		if rule.Scene == "private" {
			rule.Scene = "friend"
		}
		if rule.Scene == "p" {
			rule.Scene = "f"
		}
		rules = append(rules, rule)
	}

	corpus := Corpus{
		rules: rules,
	}
	plugin := &essentials.Plugin{
		Name:    "语料库回复",
		Enabled: base.Config.Plugins.Corpus.Enable,
		Handler: &corpus,
	}
	return essentials.Register(plugin)
}

func (c *Corpus) ReceiveMessage(messageStruct *bot.Message, send bot.Session) {
	text := messageStruct.PlainText
	for _, v := range c.rules {
		if match := v.Pattern.MatchString(text); match {
			if v.Scene != "a" && v.Scene != "all" {
				if !strings.HasPrefix(string(messageStruct.Scene), v.Scene) {
					continue
				}
			}
			if v.Users != nil {
				userId := messageStruct.UserID
				if !slices.Contains(v.Users, userId) {
					continue
				}
			}
			if v.Groups != nil && messageStruct.Scene == "group" {
				groupId := messageStruct.GroupID
				if !slices.Contains(v.Groups, groupId) {
					continue
				}
			}

			if v.Message != nil {
				segments := v.Message
				if v.IsAt && messageStruct.Scene == bot.Group {
					segments = append([]bot.Segment{bot.Mention(messageStruct.UserID)}, segments...)
				}
				if v.IsReply {
					send.Reply(messageStruct, segments...)
				} else {
					send.Send(messageStruct, segments...)
				}
			}
			break
		}
	}
}
