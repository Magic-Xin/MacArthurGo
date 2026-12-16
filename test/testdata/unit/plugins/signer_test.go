package plugins

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
)

func signerMessage(scene bot.Scene, cmd string) *bot.Message {
	m := &bot.Message{Scene: scene, SelfID: 900, UserID: 200, Seq: 42, Segments: []bot.Segment{bot.Text(cmd)}}
	if scene == bot.Group {
		m.GroupID = 100
	}
	m.Parse()
	return m
}

func TestSignerCommands(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer private" || r.URL.RawQuery != "" || r.ContentLength > 0 {
			t.Error("unexpected request credentials or payload")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /prefix/api/sign/info":
			fmt.Fprint(w, `{"count":37659761,"p05_ns":1800,"p50_ns":1900,"p95_ns":2000,"uptime_seconds":1267394}`)
		case "POST /prefix/api/sign/self-test":
			fmt.Fprint(w, `{"version":54395,"origin":"245678ab0987","signed":"567230c67d0000","time_cost_ns":2100}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	plugin := newSignerPlugin(base.SignServerConfig{Address: srv.URL + "/prefix/", AuthToken: "private"})
	for _, scene := range []bot.Scene{bot.Group, bot.Friend} {
		for cmd, want := range map[string]string{
			"/signer info": "SecSign:\n  Count: 37659761\n  AvgTimeCost:\n    [P05]: 1800ns\n    [P50]: 1900ns\n    [P95]: 2000ns\nUptime: 14d 16h 3m 14s",
			"/sign":        "Origin: 245678ab0987\nSigned: 567230c67d0000\nTimeCost: 2100ns",
		} {
			api := &chatAPI{}
			m := signerMessage(scene, cmd)
			plugin.ReceiveMessage(m, api.session(t))
			parts := api.last(t)
			if len(api.sent) != 1 || api.targets[0] != m.Target() || len(parts) != 2 || parts[0].Type != bot.ReplyKind || parts[0].Seq != m.Seq || parts[1].Type != bot.TextKind || parts[1].Text != want {
				t.Fatalf("%s %s: %#v", scene, cmd, parts)
			}
		}
	}
	api := &chatAPI{}
	for _, cmd := range []string{"/signer", "/signer other", "/signer info extra", "/sign hello", "/signature"} {
		plugin.ReceiveMessage(signerMessage(bot.Group, cmd), api.session(t))
	}
	disabled := newSignerPlugin(base.SignServerConfig{})
	if disabled != nil {
		t.Fatal("registered without a server")
	}
	for _, cmd := range []string{"/signer info", "/sign"} {
		disabled.ReceiveMessage(signerMessage(bot.Friend, cmd), api.session(t))
	}
	if len(api.sent) != 0 || calls.Load() != 4 {
		t.Fatalf("unexpected replies %v or request count %d", api.sent, calls.Load())
	}
}

func TestSignerErrorReply(t *testing.T) {
	for _, tc := range []struct {
		cmd    string
		status int
		body   string
	}{
		{"/signer info", 401, "secret"},
		{"/signer info", 200, "{}"},
		{"/sign", 200, `{"origin":"secret","signed":"aa","time_cost_ns":1}`},
		{"/sign", 200, strings.Repeat("x", 4097)},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		api := &chatAPI{}
		newSignerPlugin(base.SignServerConfig{Address: srv.URL}).ReceiveMessage(signerMessage(bot.Group, tc.cmd), api.session(t))
		srv.Close()
		parts := api.last(t)
		if len(parts) != 2 || parts[0].Seq != 42 || parts[1].Text != "SignServer 请求失败，请稍后重试。" {
			t.Fatalf("unexpected error reply: %v", parts)
		}
	}
}
