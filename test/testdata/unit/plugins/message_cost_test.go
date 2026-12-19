package plugins

import (
	"testing"
	"time"
)

func TestPicCommands(t *testing.T) {
	pattern, err := compilePicCommands([]string{"/search", "/s+", "搜图", ""})
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{"/search": true, "/searching": false, "副本 /search!": true, "搜图一下": true, "/s+": true, "/ss": false, "普通消息": false} {
		if pattern.MatchString(text) != want {
			t.Errorf("unexpected match for %q", text)
		}
	}
	if p, err := compilePicCommands(nil); p != nil || err != nil {
		t.Fatal("unexpected empty command pattern")
	}
}
func TestRepeatPrune(t *testing.T) {
	now := time.Now()
	r := Repeat{repeatMap: map[int64]repeatState{1: {lastSeen: now.Add(-repeatTTL)}, 2: {lastSeen: now.Add(-repeatTTL + time.Minute)}}}
	if _, ok := r.previous(2, now); !ok || len(r.repeatMap) != 1 {
		t.Fatal("expired groups were not pruned")
	}
	if _, ok := r.previous(2, now.Add(time.Minute)); ok {
		t.Fatal("stale repeat before next sweep")
	}
}
func BenchmarkPicCommandMatch(b *testing.B) {
	re, err := compilePicCommands([]string{"/search", "/搜图"})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		re.MatchString("今天下午测试一下机器人，看看群聊消息处理效果。")
	}
}
