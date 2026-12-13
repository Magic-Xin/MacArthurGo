package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Start the actual entry point in an isolated directory. All network traffic
// stays on the mock Milky server, including startup requests and plugin calls.
func TestMilkyBotLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Interrupt is not supported on Windows")
	}
	if os.Getenv("MACARTHURGO_LIFECYCLE_HELPER") == "1" {
		if err := run([]string{"bot.json"}); err != nil {
			t.Fatal(err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	seen := make(chan string, 16)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Error("missing token")
			w.WriteHeader(401)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/milky/")
		data := "{}"
		switch path {
		case "event":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			for _, msg := range []string{
				`{"event_type":"message_receive","self_id":11,"data":{"message_scene":"group","sender_id":999,"peer_id":77,"message_seq":2,"segments":[{"type":"text","data":{"text":"/help"}}]}}`,
				`{"event_type":"message_receive","self_id":11,"data":{"message_scene":"group","sender_id":22,"peer_id":77,"message_seq":3,"segments":[{"type":"reply","data":{"message_seq":1}},{"type":"text","data":{"text":"/origin"}}]}}`,
				`{"event_type":"message_receive","self_id":11,"data":{"message_scene":"friend","sender_id":22,"peer_id":22,"message_seq":4,"segments":[{"type":"text","data":{"text":"/help"}}]}}`,
			} {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
					t.Error(err)
					return
				}
			}
			_, _, _ = conn.ReadMessage()
			return
		case "api/get_login_info":
			data = `{"uin":11,"nickname":"bot"}`
		case "api/get_group_list":
			data = `{"groups":[{"group_id":77}]}`
		case "api/get_friend_list":
			data = `{"friends":[{"user_id":22}]}`
		case "api/get_message":
			var ref struct {
				Scene string `json:"message_scene"`
				Peer  int64  `json:"peer_id"`
				Seq   int64  `json:"message_seq"`
			}
			if json.NewDecoder(r.Body).Decode(&ref) != nil || ref.Peer != 77 || ref.Seq != 1 || ref.Scene != "group" {
				t.Errorf("lookup: %+v", ref)
			}
			data = `{"message":{"message_scene":"group","peer_id":77,"sender_id":55,"message_seq":1,"segments":[{"type":"image","data":{"temp_url":"https://example.org/a.jpg"}}]}}`
		case "api/send_group_message", "api/send_private_message":
			var req struct {
				Group   int64 `json:"group_id"`
				User    int64 `json:"user_id"`
				Message []struct {
					Type string
					Data struct {
						Text string
						Seq  int64 `json:"message_seq"`
					}
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			if path == "api/send_group_message" {
				if req.Group != 77 || len(req.Message) != 2 || req.Message[0].Data.Seq != 3 || !strings.Contains(req.Message[1].Data.Text, "https://example.org/a.jpg") {
					t.Errorf("unexpected group response: %+v", req)
				}
			} else if req.User != 22 || len(req.Message) != 1 || !strings.Contains(req.Message[0].Data.Text, "/help") {
				t.Errorf("unexpected friend response: %+v", req)
			}
			data = `{"message_seq":12,"time":123}`
		default:
			t.Errorf("unexpected endpoint %s", path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"status":"ok","retcode":0,"data":%s}`, data)
		seen <- path
	}))
	defer server.Close()
	dir := t.TempDir()
	cfg := fmt.Sprintf(`{"address":"%s/milky","authToken":"test","bannedList":[999],"plugins":{"originPic":{"enable":true,"args":["/origin"]}}}`, server.URL)
	if err := os.WriteFile(filepath.Join(dir, "bot.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMilkyBotLifecycle$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "MACARTHURGO_LIFECYCLE_HELPER=1")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	pending := map[string]bool{"api/get_login_info": true, "api/get_group_list": true, "api/get_friend_list": true, "api/get_message": true, "api/send_group_message": true, "api/send_private_message": true}
	for len(pending) > 0 {
		select {
		case path := <-seen:
			if !pending[path] {
				t.Errorf("duplicate request: %s", path)
			}
			delete(pending, path)
		case err := <-done:
			t.Fatalf("bot stopped before %v: %v\n%s", pending, err, output.String())
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || !strings.Contains(output.String(), "Shutdown complete") {
		t.Fatalf("shutdown: %v\n%s", err, output.String())
	}
}
