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

func TestFormatSignTime(t *testing.T) {
	for ns, want := range map[uint64]string{
		0:              "0ns",
		999:            "999ns",
		1_000:          "1µs",
		1_800:          "1.8µs",
		999_999:        "999.999µs",
		1_000_000:      "1ms",
		999_999_999:    "999.999999ms",
		1_000_000_000:  "1s",
		60_000_000_000: "60s",
		60_000_000_001: "60.000000001s",
	} {
		if got := formatSignTime(ns); got != want {
			t.Errorf("formatSignTime(%d) = %q, want %q", ns, got, want)
		}
	}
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
			fmt.Fprint(w, `{"count":37659761,"p05_ns":850,"p50_ns":1900,"p95_ns":2250000,"uptime_seconds":1267394}`)
		case "POST /prefix/api/sign/self-test":
			fmt.Fprint(w, `{"version":54395,"origin":"245678ab0987","signed":"567230c67d0000","time_cost_ns":1250000000}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	plugin := newSignerPlugin(base.SignServerConfig{Address: srv.URL + "/prefix/", AuthToken: "private"})
	for _, scene := range []bot.Scene{bot.Group, bot.Friend} {
		for cmd, want := range map[string]string{
			"/signer": "SecSign:\n  Count: 37659761\n  AvgTimeCost:\n    [P05]: 850ns\n    [P50]: 1.9µs\n    [P95]: 2.25ms\nUptime: 14d 16h 3m 14s",
			"/sign":   "Origin: 245678ab0987\nSigned: 567230c67d0000\nTimeCost: 1.25s",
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
	for _, cmd := range []string{"/signer info", "/signer other", "/signer info extra", "/sign hello", "/signature"} {
		plugin.ReceiveMessage(signerMessage(bot.Group, cmd), api.session(t))
	}
	disabled := newSignerPlugin(base.SignServerConfig{})
	if disabled != nil {
		t.Fatal("registered without a server")
	}
	for _, cmd := range []string{"/signer", "/sign"} {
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
		{"/signer", 401, "secret"},
		{"/signer", 200, "{}"},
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
