package plugins

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
)

type parallelMembers struct {
	bot.API
	started chan int64
	release chan struct{}
}

func (m *parallelMembers) Members(ctx context.Context, id int64) ([]bot.Contact, error) {
	m.started <- id
	if id == 10 {
		select {
		case <-m.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []bot.Contact{{UserID: 1}, {UserID: id}}, nil
}

func TestParallelMemberLookup(t *testing.T) {
	api := &parallelMembers{started: make(chan int64, 3), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	session := bot.Session{API: api, Ctx: ctx}
	d := &DailyWaifu{}
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	lookup := func(id int64) {
		wg.Go(func() {
			pairs, err := d.pairs(session, id, false)
			if err != nil || pairs[1].UserID != id {
				t.Errorf("bad result for group %d: %v", id, err)
			}
		})
	}
	lookup(10)
	if got := awaitChatEvent(t, api.started); got != 10 {
		t.Fatal(got)
	}
	lookup(10)
	lookup(11)
	if got := awaitChatEvent(t, api.started); got != 11 {
		t.Fatal(got)
	}
	close(api.release)
	wg.Wait()
	if len(api.started) > 0 {
		t.Fatal("duplicate same-group members request")
	}
}

func TestParallelBiliRefresh(t *testing.T) {
	previous := essentials.HTTPClient
	defer func() { essentials.HTTPClient = previous }()
	var requests atomic.Int32
	essentials.HTTPClient = &http.Client{Transport: chatTestTransport(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return grokTestResponse(200, `{"code":0,"data":{"wbi_img":{"img_url":"https://example.org/0123456789abcdef0123456789abcdef.png","sub_url":"https://example.org/0123456789abcdef0123456789abcdef.png"}}}`), nil
	})}
	var keys WbiKeys
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			u := &url.URL{Scheme: "https", Host: "example.org"}
			if err := keys.Sign(t.Context(), u); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := requests.Load(); got != 1 {
		t.Fatalf("got %d refresh requests", got)
	}
}
