package jmcomic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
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

	jmapi "github.com/laoin114514/jmapi"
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
	if result.UploadName != "JM1496089-chapter-1.pdf" {
		t.Fatalf("upload name = %q, want %q", result.UploadName, "JM1496089-chapter-1.pdf")
	}
	if stat, err := os.Stat(result.Path); err != nil || stat.Size() == 0 {
		t.Fatalf("encrypted PDF not produced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(result.WorkDir, "images")); !os.IsNotExist(err) {
		t.Fatalf("image work directory not cleaned: %v", err)
	}
}

func TestJMDownloadAlbumUsesIDAsUploadName(t *testing.T) {
	mockJMTransport(t, func(*http.Request) string {
		return `{"code":200,"data":{"id":"1501700","series_id":"0","name":"long chapter","images":["00001.jpg"]}}`
	})
	baseTransport := http.DefaultTransport
	http.DefaultTransport = jmTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/album" {
			body := `{"code":200,"data":{"id":"1501700","name":"超长标题测试 #测试 [漢化] 酔於精靈 2 #低氣壓系巨乳精靈老師那讓人沉醉的甜蜜獎勵性愛 [DL版]","episode_list":[{"id":"1501700"}]}}`
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
		}
		return baseTransport.RoundTrip(request)
	})
	service, err := NewService(Options{DataDir: t.TempDir(), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.DownloadAlbum(context.Background(), "1501700", "test-password")
	if err != nil {
		t.Fatal(err)
	}
	if result.UploadName != "JM1501700.pdf" {
		t.Fatalf("upload name = %q, want %q", result.UploadName, "JM1501700.pdf")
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

func TestJMDownloadPreservesImageRowsWithHTMLScrambleTemplate(t *testing.T) {
	for _, test := range []struct {
		name, photoID, template string
		rows                    []int
	}{
		{
			name:     "legacy chapter 82243",
			photoID:  "82243",
			template: `<html><script>var scramble_id = 220980;</script></html>`,
			rows:     []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22},
		},
		{
			name:     "ten scrambled strips with a remainder",
			photoID:  "230000",
			template: `<html><script>var scramble_id = 220980;</script></html>`,
			rows:     []int{21, 22, 19, 20, 17, 18, 15, 16, 13, 14, 11, 12, 9, 10, 7, 8, 5, 6, 0, 1, 2, 3, 4},
		},
		{
			name:     "legacy chapter with unavailable template",
			photoID:  "82243",
			template: `<html>temporarily unavailable</html>`,
			rows:     []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			mockJMTransport(t, func(*http.Request) string {
				return fmt.Sprintf(`{"code":200,"data":{"id":%q,"series_id":"0","images":["00001.png"]}}`, test.photoID)
			})
			original := image.NewRGBA(image.Rect(0, 0, 8, len(test.rows)))
			for y := range test.rows {
				for x := 0; x < 8; x++ {
					original.SetRGBA(x, y, color.RGBA{R: uint8(y * 10), G: uint8(x * 30), B: uint8(y * 7), A: 255})
				}
			}
			wireImage := image.NewRGBA(original.Bounds())
			for y, sourceRow := range test.rows {
				for x := 0; x < 8; x++ {
					wireImage.Set(x, y, original.At(x, sourceRow))
				}
			}
			var encoded bytes.Buffer
			if err := png.Encode(&encoded, wireImage); err != nil {
				t.Fatal(err)
			}
			transport := http.DefaultTransport
			http.DefaultTransport = jmTestTransport(func(request *http.Request) (*http.Response, error) {
				body := test.template
				if strings.HasPrefix(request.URL.Path, "/media/photos/") {
					body = encoded.String()
				} else if request.URL.Path != "/chapter_view_template" {
					return transport.RoundTrip(request)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
			})
			service, err := NewService(Options{DataDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			option := service.downloadOption(t.TempDir(), []string{fallbackAPIDomains[0]})
			option.Download.Image.Suffix = ".png"
			downloader := jmapi.NewDownloader(option)
			downloader.RegisterPlugin(photoSourceNormalizer{})
			photo, err := downloader.DownloadPhoto(test.photoID)
			if err != nil {
				t.Fatal(err)
			}
			if err := downloader.RaiseIfHasFailures(); err != nil {
				t.Fatal(err)
			}
			if photo.ScrambleID != "220980" || len(downloader.SuccessImages[photo.ID]) != 1 {
				t.Fatalf("invalid decoding metadata or missing image: scramble=%q, paths=%v", photo.ScrambleID, downloader.SuccessImages)
			}
			file, err := os.Open(downloader.SuccessImages[photo.ID][0])
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			decoded, err := png.Decode(file)
			if err != nil {
				t.Fatal(err)
			}
			if decoded.Bounds() != original.Bounds() {
				t.Fatalf("image bounds=%v, want %v", decoded.Bounds(), original.Bounds())
			}
			for y := range test.rows {
				for x := 0; x < 8; x++ {
					if decoded.At(x, y) != original.At(x, y) {
						t.Fatalf("row %d column %d changed: got %v, want %v", y, x, decoded.At(x, y), original.At(x, y))
					}
				}
			}
		})
	}
}

func TestJMScrambleIDNormalization(t *testing.T) {
	for _, test := range []struct{ value, want string }{
		{"", "220980"}, {"<nil>", "220980"}, {"0", "220980"}, {"-1", "220980"},
		{"invalid", "220980"}, {" 220980 ", "220980"}, {"9999999", "9999999"},
	} {
		photo := &jmapi.PhotoDetail{ScrambleID: test.value}
		if err := (photoSourceNormalizer{}).BeforePhoto(jmapi.PluginContext{}, photo); err != nil {
			t.Fatal(err)
		}
		if photo.ScrambleID != test.want {
			t.Errorf("scramble ID %q became %q, want %q", test.value, photo.ScrambleID, test.want)
		}
	}
}
