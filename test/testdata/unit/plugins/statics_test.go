package plugins

import (
	"MacArthurGo/internal/bot"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStaticsImportsAndUpdatesOnlyChangedGroups(t *testing.T) {
	dir := t.TempDir()
	day := time.Now().Format(staticsDateLayout)
	if err := os.WriteFile(filepath.Join(dir, day+".json"), []byte(`{"1":{"hourly":[3],"words":{"old":50}},"2":{"hourly":[7]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *staticsStore {
		s, err := newStaticsStore(dir, 2)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.db.Close() })
		return s
	}
	s := open()
	if s.getHourly(day, 1)[0] != 3 || len(s.dirty) != 0 {
		t.Fatal("legacy import failed")
	}
	s.incrementMessage(day, 1, 0)
	if len(s.dirty) != 1 || s.getHourly(day, 1)[0] != 4 {
		t.Fatal("expected one updated group")
	}
	if err := s.flush(); err != nil {
		t.Fatal(err)
	}
	if len(s.dirty) != 0 {
		t.Fatal("flush left dirty groups")
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if s.getHourly(day, 1)[0] != 4 || s.getHourly(day, 2)[0] != 7 {
		t.Fatal("counts lost or imported twice")
	}
	if img, err := new(Statics).renderLineChart(day, s.getHourly(day, 1)); err != nil || len(img) == 0 {
		t.Fatalf("chart: %v", err)
	}
}
func TestStaticsFlushFailurePreservesPendingCounts(t *testing.T) {
	s, err := newStaticsStore(t.TempDir(), 2)
	if err != nil {
		t.Fatal(err)
	}
	s.db.Close()
	s.incrementMessage(time.Now().Format(staticsDateLayout), 1, 1)
	if s.flush() == nil || len(s.dirty) != 1 {
		t.Fatal("pending counts lost after write error")
	}
}

func TestParallelChartsUseOrderedSnapshots(t *testing.T) {
	cfg := useChatTestConfig(t)
	cfg.Plugins.Statics.ChartArgsMap = map[string]string{"today": "/chart"}
	s := &Statics{store: &staticsStore{data: make(map[statKey]hourlyCounts), dirty: make(map[statKey]hourlyCounts)}}
	var api [2]chatAPI
	var jobs [2]func()
	for i := range jobs {
		m := &bot.Message{Time: time.Now().Unix(), Scene: bot.Group, GroupID: 100, Command: "/chart"}
		jobs[i] = s.PrepareMessage(m, api[i].session(t), false)
		if jobs[i] == nil {
			t.Fatal("missing render job")
		}
	}
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Go(job)
	}
	wg.Wait()
	for i, want := range []string{"总计 1 条", "总计 2 条"} {
		if got := api[i].last(t)[1].Text; !strings.Contains(got, want) {
			t.Fatalf("chart %d: %s", i, got)
		}
	}
}
