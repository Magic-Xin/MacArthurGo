package plugins

import (
	"os"
	"path/filepath"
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
