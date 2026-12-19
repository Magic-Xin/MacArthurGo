package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
)

type statKey struct {
	day   string
	group int64
}
type hourlyCounts [24]int64

type staticsStore struct {
	db        *sql.DB
	retention int
	mu        sync.RWMutex
	data      map[statKey]hourlyCounts
	dirty     map[statKey]hourlyCounts
	cutoff    string
	flushWG   sync.WaitGroup
}

func newStaticsStore(dir string, retention int) (*staticsStore, error) {
	if dir == "" {
		dir = defaultDataDir
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", filepath.Join(dir, "statics.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &staticsStore{db: db, retention: max(2, retention), data: make(map[statKey]hourlyCounts), dirty: make(map[statKey]hourlyCounts)}
	if err := s.load(dir); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *staticsStore) oldestDay() string {
	return time.Now().AddDate(0, 0, 1-s.retention).Format(staticsDateLayout)
}

func (s *staticsStore) load(dir string) error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS hourly_stats (
 day TEXT NOT NULL, group_id INTEGER NOT NULL, counts BLOB NOT NULL, PRIMARY KEY(day,group_id))`); err != nil {
		return err
	}
	rows, err := s.db.Query("SELECT day, group_id, counts FROM hourly_stats WHERE day >= ?", s.oldestDay())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key statKey
		var raw []byte
		var hours hourlyCounts
		if err := rows.Scan(&key.day, &key.group, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &hours); err != nil {
			return err
		}
		s.data[key] = hours
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Old daily files are read-only migration inputs. Never count an imported group twice.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		day, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || entry.IsDir() || day < s.oldestDay() {
			continue
		}
		if _, err := time.Parse(staticsDateLayout, day); err != nil {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		var groups map[string]struct {
			Hourly hourlyCounts `json:"hourly"`
		}
		err = json.NewDecoder(file).Decode(&groups)
		file.Close()
		if err != nil {
			log.Printf("Skip invalid legacy statistics %s: %v", day, err)
			continue
		}
		for id, stats := range groups {
			gid, err := strconv.ParseInt(id, 10, 64)
			if err != nil || gid <= 0 {
				continue
			}
			key := statKey{day, gid}
			if _, ok := s.data[key]; !ok {
				s.data[key] = stats.Hourly
				s.dirty[key] = stats.Hourly
			}
		}
	}
	return s.flush()
}

func (s *staticsStore) incrementMessage(day string, group int64, hour int) {
	if hour < 0 || hour >= 24 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if day < s.cutoff {
		return
	}
	key := statKey{day, group}
	hours := s.data[key]
	hours[hour]++
	s.data[key] = hours
	s.dirty[key] = hours
}

func (s *staticsStore) getHourly(day string, group int64) hourlyCounts {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data[statKey{day, group}]
}

func (s *staticsStore) startAutoFlush(ctx context.Context) {
	s.flushWG.Go(func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.flush(); err != nil {
					log.Printf("Flush group statistics: %v", err)
				}
			}
		}
	})
}

// A single worker writes snapshots. Stop waits for it before flushing the final batch.
func (s *staticsStore) flush() error {
	cutoff := s.oldestDay()
	s.mu.RLock()
	expire := cutoff != s.cutoff
	batch := maps.Clone(s.dirty)
	s.mu.RUnlock()
	if len(batch) == 0 && !expire {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if expire {
		if _, err := tx.Exec("DELETE FROM hourly_stats WHERE day < ?", cutoff); err != nil {
			return err
		}
	}
	for k, counts := range batch {
		if k.day < cutoff {
			continue
		}
		raw, err := json.Marshal(counts)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO hourly_stats(day,group_id,counts) VALUES(?,?,?)", k.day, k.group, raw); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if expire {
		s.cutoff = cutoff
		for k := range s.data {
			if k.day < cutoff {
				delete(s.data, k)
				delete(s.dirty, k)
			}
		}
	}
	for k, counts := range batch {
		if s.dirty[k] == counts {
			delete(s.dirty, k)
		}
	}
	return nil
}
