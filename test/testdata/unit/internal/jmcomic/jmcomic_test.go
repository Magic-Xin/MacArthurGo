package jmcomic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type jmTestTransport func(*http.Request) (*http.Response, error)

func (f jmTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func mockJMTransport(t *testing.T, chapter func(*http.Request) string) *[]string {
	t.Helper()
	previous := http.DefaultTransport
	var mu sync.Mutex
	var domains []string
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 8, 24))); err != nil {
		t.Fatal(err)
	}
	http.DefaultTransport = jmTestTransport(func(request *http.Request) (*http.Response, error) {
		var body string
		switch request.URL.Path {
		case "/chapter":
			if !strings.HasSuffix(request.Header.Get("tokenparam"), ",2.1.14") {
				t.Errorf("outdated app version: %s", request.Header.Get("tokenparam"))
			}
			mu.Lock()
			domains = append(domains, request.URL.Host)
			mu.Unlock()
			body = chapter(request)
		case "/album":
			body = `{"code":200,"data":{"id":"1496089","name":"test album","episode_list":[{"id":"1496089"}]}}`
		case "/chapter_view_template":
			body = `{"code":200,"data":{"scramble_id":"9999999"}}`
		case "/setting":
			body = `{"code":200,"data":{}}`
		default:
			if strings.HasPrefix(request.URL.Path, "/media/photos/") {
				body = imageData.String()
			} else {
				// Leave discovery unavailable to exercise the fallback API nodes.
				body = "domain discovery unavailable"
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = previous })
	return &domains
}

func TestJMDownloadRetriesEmptyChapterMetadata(t *testing.T) {
	domains := mockJMTransport(t, func(request *http.Request) string {
		images := `[]`
		if request.URL.Host == fallbackAPIDomains[1] {
			images = `["00001.jpg","00002.jpg"]`
		}
		return fmt.Sprintf(`{"code":200,"data":{"id":"1496089","series_id":"0","name":"test chapter","images":%s}}`, images)
	})
	service, err := NewService(Options{DataDir: t.TempDir(), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.DownloadChapter(context.Background(), "1496089", 1, "test-password")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*domains, fallbackAPIDomains[:2]) {
		t.Fatalf("chapter API nodes tried = %v, want %v", *domains, fallbackAPIDomains[:2])
	}
	if result.PageCount != 2 {
		t.Fatalf("downloaded %d pages, want 2", result.PageCount)
	}
	if stat, err := os.Stat(result.Path); err != nil || stat.Size() == 0 {
		t.Fatalf("encrypted PDF not produced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(result.WorkDir, "images")); !os.IsNotExist(err) {
		t.Fatalf("image work directory not cleaned: %v", err)
	}
}

func TestJMAllEmptyNodesFailAndCleanUp(t *testing.T) {
	domains := mockJMTransport(t, func(*http.Request) string {
		return `{"code":200,"data":{"id":"1496089","series_id":"0","name":"test chapter","images":[]}}`
	})
	dir := t.TempDir()
	service, err := NewService(Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.DownloadAlbum(context.Background(), "1496089", "test-password")
	if err == nil || !strings.Contains(err.Error(), "empty image list") {
		t.Fatalf("expected explicit incomplete metadata error, got %v", err)
	}
	if !reflect.DeepEqual(*domains, fallbackAPIDomains) {
		t.Fatalf("chapter retries were unbounded or skipped nodes: %v", *domains)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed download left temporary files: %v, %v", entries, err)
	}
}

func TestJMCancelStopsNodeRetries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	domains := mockJMTransport(t, func(*http.Request) string {
		cancel()
		return `{"code":200,"data":{"id":"1496089","series_id":"0","images":[]}}`
	})
	service, err := NewService(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.DownloadChapter(ctx, "1496089", 1, "test-password")
	if !errors.Is(err, context.Canceled) || len(*domains) != 1 {
		t.Fatalf("canceled download continued retries: domains=%v, err=%v", *domains, err)
	}
}
