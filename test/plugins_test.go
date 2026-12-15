package test

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/internal/urlmatch"
	"MacArthurGo/plugins"
	"context"
	"errors"
	"strings"
	"testing"
)

type pairAPI struct {
	bot.API
	calls int
	sent  [][]bot.Segment
	fail  bool
}

func (p *pairAPI) Members(ctx context.Context, id int64) ([]bot.Contact, error) {
	p.calls++
	if p.fail {
		return nil, errors.New("lookup failed")
	}
	return []bot.Contact{{UserID: 10}, {UserID: 20, Nickname: "two"}}, nil
}
func (p *pairAPI) Send(_ context.Context, _ bot.Target, s []bot.Segment) (bot.Receipt, error) {
	p.sent = append(p.sent, s)
	return bot.Receipt{Seq: 1}, nil
}
func TestDailyWaifuLazyLoadAndFailure(t *testing.T) {
	old := base.Config
	base.Config = &base.Configuration{}
	defer func() { base.Config = old }()
	base.Config.Plugins.Waifu.Args = []string{"/w"}
	d := &plugins.DailyWaifu{}
	api := &pairAPI{fail: true}
	session := bot.Session{Ctx: t.Context(), API: api}
	m := &bot.Message{Scene: bot.Group, GroupID: 1, UserID: 10, Seq: 42, Command: "/w"}
	d.ReceiveMessage(m, session)
	if len(api.sent) != 1 || !strings.Contains(api.sent[0][1].Text, "失败") {
		t.Fatal(api.sent)
	}
	api.fail = false
	for range 2 {
		d.ReceiveMessage(m, session)
	}
	if api.calls != 2 || len(api.sent) != 3 || api.sent[1][0].Seq != 42 || !strings.Contains(api.sent[2][1].Text, "two") {
		t.Fatalf("calls=%d sent=%v", api.calls, api.sent)
	}
	m.GroupID = 2
	d.ReceiveMessage(m, session)
	if api.calls != 3 {
		t.Fatal("pairings leaked across groups")
	}
}

func TestBiliURLMatchers(t *testing.T) {
	tests := []struct {
		name  string
		match func(string) (string, bool)
		input string
		want  string
	}{
		{name: "desktop video", match: urlmatch.BiliVideoID, input: "https://www.bilibili.com/video/BV1abc", want: "BV1abc"},
		{name: "mobile video", match: urlmatch.BiliVideoID, input: "https://m.bilibili.com/video/av123", want: "av123"},
		{name: "localized desktop video", match: urlmatch.BiliVideoID, input: "https://www.bilibili.com/zh-Hans/video/BV1UnCRzbEZD/?p=1", want: "BV1UnCRzbEZD"},
		{name: "localized mobile video", match: urlmatch.BiliVideoID, input: "https://m.bilibili.com/zh-Hant/video/av123", want: "av123"},
		{name: "live room", match: urlmatch.BiliLiveRoomID, input: "https://live.bilibili.com/12345", want: "12345"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := test.match(test.input)
			if !ok || got != test.want {
				t.Fatalf("match = %q, %v; want %q, true", got, ok, test.want)
			}
		})
	}
}
