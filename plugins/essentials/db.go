package essentials

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
)

var (
	dbMu sync.RWMutex
	db   *sql.DB
)

var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func OpenDatabase(path string) error {
	// The cache may hold AI prompts. Restrict file access before SQLite
	// creates any tables or journal files.
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return fmt.Errorf("open cache file: %w", err)
		}
		err = f.Chmod(0600)
		closeErr := f.Close()
		if err != nil {
			return fmt.Errorf("secure cache file: %w", err)
		}
		if closeErr != nil {
			return closeErr
		}
	}
	opened, err := sql.Open("sqlite3", path)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	if err := opened.Ping(); err != nil {
		opened.Close()
		return fmt.Errorf("ping database: %w", err)
	}
	opened.SetMaxOpenConns(1)

	dbMu.Lock()
	previous := db
	db = opened
	dbMu.Unlock()
	if previous != nil {
		_ = previous.Close()
	}
	return nil
}

func CloseDatabase() error {
	dbMu.Lock()
	opened := db
	db = nil
	dbMu.Unlock()
	if opened == nil {
		return nil
	}
	return opened.Close()
}

func database() (*sql.DB, error) {
	dbMu.RLock()
	defer dbMu.RUnlock()
	if db == nil {
		return nil, errors.New("database is not open")
	}
	return db, nil
}

func CreateDB(table string, key []string, value []string) error {
	if len(key) != len(value) {
		return errors.New("key length not equal to value length")
	}
	if !validIdentifier(table) {
		return fmt.Errorf("invalid table name %q", table)
	}

	cmd := "CREATE TABLE IF NOT EXISTS " + quoteIdentifier(table) + "("
	for i, k := range key {
		if !validIdentifier(k) {
			return fmt.Errorf("invalid column name %q", k)
		}
		if i > 0 {
			cmd += ","
		}
		cmd += quoteIdentifier(k) + " " + value[i]
	}
	cmd += ")"

	opened, err := database()
	if err != nil {
		return err
	}
	_, err = opened.Exec(cmd)
	if err != nil {
		return err
	}
	return nil
}

func InsertDB(table string, keys []string, values []any) error {
	if len(keys) != len(values) {
		return errors.New("key length not equal to value length")
	}
	if !validIdentifier(table) || !validIdentifiers(keys) {
		return errors.New("invalid database identifier")
	}

	quoted := make([]string, len(keys))
	placeholders := make([]string, len(keys))
	for i, key := range keys {
		quoted[i] = quoteIdentifier(key)
		placeholders[i] = "?"
	}
	cmd := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", quoteIdentifier(table), strings.Join(quoted, ", "), strings.Join(placeholders, ", "))

	opened, err := database()
	if err != nil {
		return err
	}
	_, err = opened.Exec(cmd, values...)
	if err != nil {
		return err
	}
	return nil
}

func SelectDB(table string, target string, whereColumn string, whereValue any) ([]map[string]any, error) {
	if !validIdentifiers([]string{table, target, whereColumn}) {
		return nil, errors.New("invalid database identifier")
	}
	cmd := fmt.Sprintf("SELECT %s FROM %s WHERE %s = ?", quoteIdentifier(target), quoteIdentifier(table), quoteIdentifier(whereColumn))
	opened, err := database()
	if err != nil {
		return nil, err
	}
	query, err := opened.Query(cmd, whereValue)
	if err != nil {
		return nil, err
	}
	defer query.Close()

	columns, err := query.Columns()
	if err != nil {
		return nil, err
	}

	values := make([]any, len(columns))
	valuePtr := make([]any, len(columns))
	result := make([]map[string]any, 0)
	for query.Next() {
		for i := range columns {
			valuePtr[i] = &values[i]
		}
		err = query.Scan(valuePtr...)
		if err != nil {
			return nil, err
		}
		row := make(map[string]any)
		for i, col := range columns {
			var v any
			val := values[i]
			b, ok := val.([]byte)
			if ok {
				v = string(b)
			} else {
				v = val
			}
			row[col] = v
		}
		result = append(result, row)
	}
	if err = query.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func UpdateDB(table string, whereColumn string, whereValue any, keys []string, values []any) error {
	if len(keys) != len(values) {
		return errors.New("key length not equal to value length")
	}
	if !validIdentifier(table) || !validIdentifier(whereColumn) || !validIdentifiers(keys) {
		return errors.New("invalid database identifier")
	}

	assignments := make([]string, len(keys))
	for i, key := range keys {
		assignments[i] = quoteIdentifier(key) + " = ?"
	}
	cmd := fmt.Sprintf("UPDATE %s SET %s WHERE %s = ?", quoteIdentifier(table), strings.Join(assignments, ", "), quoteIdentifier(whereColumn))
	args := append(append([]any{}, values...), whereValue)
	opened, err := database()
	if err != nil {
		return err
	}
	_, err = opened.Exec(cmd, args...)
	if err != nil {
		return err
	}

	return nil
}

func DeleteExpired(ctx context.Context, table string, arg string, expiration int64, interval int64) {
	if !validIdentifier(table) || !validIdentifier(arg) {
		log.Printf("Database cleanup skipped: invalid identifier")
		return
	}
	if expiration <= 0 {
		expiration = 24 * 60 * 60
	}
	if interval <= 0 {
		interval = 30 * 60
	}

	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()
	for {
		opened, err := database()
		if err != nil {
			log.Printf("Database cleanup stopped: %v", err)
			return
		}
		cmd := fmt.Sprintf("DELETE FROM %s WHERE %s < ?", quoteIdentifier(table), quoteIdentifier(arg))
		_, err = opened.Exec(cmd, time.Now().Unix()-expiration)
		if err != nil {
			log.Printf("Database delete error: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func validIdentifier(value string) bool {
	return identifierPattern.MatchString(value)
}

func validIdentifiers(values []string) bool {
	for _, value := range values {
		if !validIdentifier(value) {
			return false
		}
	}
	return true
}

func quoteIdentifier(value string) string {
	return `"` + value + `"`
}
