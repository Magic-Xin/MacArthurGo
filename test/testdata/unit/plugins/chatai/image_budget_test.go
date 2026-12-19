package chatai

import (
	"MacArthurGo/internal/bot"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestImageCountIncludesHistory(t *testing.T) {
	turns := []Turn{{Role: RoleUser}, {Role: RoleUser, Content: []bot.Segment{bot.Image("current")}}}
	for range maxChatImages {
		turns[0].Content = append(turns[0].Content, bot.Image("old"))
	}
	if _, err := grokInputs(t.Context(), turns); !errors.Is(err, ErrChatImageLimit) {
		t.Fatal(err)
	}
	if _, err := new(Gemini).RequireConversation(t.Context(), turns[1].Content, turns[:1], GeminiFlashModel); !errors.Is(err, ErrChatImageLimit) {
		t.Fatal(err)
	}
}
func TestImageBudget(t *testing.T) {
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a6l0AAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.(http.Flusher).Flush(); w.Write(png) }))
	defer srv.Close()
	budget := imageBudget{remaining: len(png)*2 - 1}
	if _, _, err := budget.fetch(t.Context(), srv.URL); err != nil {
		t.Fatal(err)
	}
	if _, _, err := budget.fetch(t.Context(), srv.URL); !errors.Is(err, ErrChatImageLimit) {
		t.Fatal(err)
	}
}
func TestRejectLargeGIFBeforeDecodingPixels(t *testing.T) {
	if _, _, err := processChatImage([]byte("GIF89a\xff\xff\xff\xff\x00\x00\x00")); !errors.Is(err, ErrChatImageLimit) {
		t.Fatal(err)
	}
}
