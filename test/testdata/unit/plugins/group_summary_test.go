package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/genai"
)

type summaryCall struct {
	group    int64
	seq      int64
	reaction rune
	cursor   int64
	parts    []bot.Segment
	page     chan bot.HistoryPage
	canceled <-chan struct{}
}
type summaryAPI struct {
	bot.API
	calls    chan summaryCall
	reactErr error
}

func (a *summaryAPI) React(ctx context.Context, group, seq int64, emoji rune) error {
	select {
	case a.calls <- summaryCall{group: group, seq: seq, reaction: emoji}:
		return a.reactErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *summaryAPI) Send(ctx context.Context, target bot.Target, parts []bot.Segment) (bot.Receipt, error) {
	select {
	case a.calls <- summaryCall{parts: parts}:
		return bot.Receipt{Seq: 42}, nil
	case <-ctx.Done():
		return bot.Receipt{}, ctx.Err()
	}
}
func (a *summaryAPI) GroupHistory(ctx context.Context, group, cursor int64, limit int) (bot.HistoryPage, error) {
	if group <= 0 || limit != 30 {
		panic("unexpected history query")
	}
	call := summaryCall{cursor: cursor, page: make(chan bot.HistoryPage, 1), canceled: ctx.Done()}
	select {
	case a.calls <- call:
	case <-ctx.Done():
		return bot.HistoryPage{}, ctx.Err()
	}
	select {
	case page := <-call.page:
		return page, nil
	case <-ctx.Done():
		return bot.HistoryPage{}, ctx.Err()
	}
}
func summaryAction(t *testing.T, send <-chan summaryCall) summaryCall {
	t.Helper()
	select {
	case call := <-send:
		return call
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
		return summaryCall{}
	}
}
func summaryReplyText(call summaryCall) string {
	for _, s := range call.parts {
		if s.Type == bot.TextKind {
			return s.Text
		}
	}
	return ""
}
func expectSummaryStarted(t *testing.T, send <-chan summaryCall) {
	t.Helper()
	call := summaryAction(t, send)
	if call.reaction != '👀' || call.seq != 321 || len(call.parts) != 0 {
		t.Fatalf("expected 👀 reaction on seq 321, got %+v", call)
	}
}
func summaryForwardContents(t *testing.T, call summaryCall) []bot.Segment {
	if len(call.parts) != 1 || len(call.parts[0].Nodes) != 3 {
		t.Fatal(call)
	}
	var result []bot.Segment
	for _, node := range call.parts[0].Nodes {
		if len(node.Segments) != 1 || node.UserID != 900 {
			t.Fatal(node)
		}
		result = append(result, node.Segments[0])
	}
	return result
}
func summaryEvent(groupID, userID int64, content string) *bot.Message {
	message := &bot.Message{SelfID: 900, Scene: "group", GroupID: groupID, UserID: userID,
		Segments: []bot.Segment{bot.Text(content)}}
	message.Sender.Nickname = "昵称"
	message.Sender.Card = "群名片"
	return message
}

func summaryCommand(groupID, userID int64, arg string) *bot.Message {
	message := summaryEvent(groupID, userID, "/sum "+arg)
	message.Seq = 321
	message.Command = "/sum"
	message.Args = []bot.Segment{bot.Text(arg)}
	return message
}

func historyMessage(groupID, id, at int64, content string) bot.Message {
	message := *summaryEvent(groupID, 2, content)
	message.Seq = id
	message.Time = at
	return message
}

func replyHistory(t *testing.T, call summaryCall, messages []bot.Message, cursor ...int64) {
	if call.page == nil {
		t.Fatal("missing history request")
	}
	page := bot.HistoryPage{Messages: messages}
	if len(cursor) > 0 {
		page.Next = &cursor[0]
	}
	call.page <- page
}

func newTestGroupSummary(t *testing.T, dir string, clock *atomic.Int64, captured chan<- []summaryMessage) *GroupSummary {
	t.Helper()
	plugin, err := newGroupSummary(dir, summaryModel{label: "[gemini-4-helium] [medium]"}, nil, func(_ context.Context, lines []summaryMessage) (summaryResult, error) {
		captured <- lines
		return summaryResult{APIElapsed: 12340 * time.Millisecond, Summary: "**话题：测试**", Roast: "**大家**讨论得很认真。转头又跑题了！"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	plugin.now = func() time.Time { return time.Unix(clock.Load(), 0) }
	return plugin
}

func waitSummaryIdle(t *testing.T, plugin *GroupSummary, groupID int64) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		plugin.mu.Lock()
		idle := plugin.inFlight[groupID] == nil
		plugin.mu.Unlock()
		if idle {
			return
		}
		select {
		case <-deadline:
			t.Fatal("summary did not finish")
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestParseSummarySelection(t *testing.T) {
	for _, test := range []struct {
		arg   string
		hours int
		count int
		valid bool
	}{
		{"1h", 1, 0, true}, {"4H", 4, 0, true}, {"25", 0, 25, true}, {"200", 0, 200, true},
		{"", 0, 0, false}, {"0h", 0, 0, false}, {"5h", 0, 0, false},
		{"24", 0, 0, false}, {"201", 0, 0, false}, {"1.5h", 0, 0, false},
	} {
		t.Run(test.arg, func(t *testing.T) {
			selection, err := parseSummarySelection([]string{test.arg})
			if (err == nil) != test.valid || (test.valid && (selection.hours != test.hours || selection.count != test.count)) {
				t.Fatalf("selection = %#v, err = %v", selection, err)
			}
		})
	}
	if _, err := parseSummarySelection(nil); err == nil {
		t.Fatal("bare /sum should show usage")
	}
}

func TestGroupSummaryHighDemand(t *testing.T) {
	previous := base.Config
	base.Config = &base.Configuration{Admin: 1}
	t.Cleanup(func() { base.Config = previous })
	plugin, err := newGroupSummary(t.TempDir(), summaryModel{}, nil, func(context.Context, []summaryMessage) (summaryResult, error) {
		return summaryResult{}, genai.APIError{Code: 503, Message: "This model is currently experiencing high demand.", Status: "UNAVAILABLE"}
	})
	if err != nil {
		t.Fatal(err)
	}
	send := make(chan summaryCall, 4)
	session := bot.Session{Ctx: t.Context(), API: &summaryAPI{calls: send}}
	plugin.Start(session)
	defer plugin.Stop()
	plugin.ReceiveMessage(summaryCommand(100, 1, "enable"), session)
	summaryAction(t, send)
	plugin.ReceiveMessage(summaryCommand(100, 1, "1h"), session)
	expectSummaryStarted(t, send)
	replyHistory(t, summaryAction(t, send), []bot.Message{historyMessage(100, 1, time.Now().Unix()-60, "测试话题")})
	if got := summaryReplyText(summaryAction(t, send)); got != geminiHighDemandMessage {
		t.Fatalf("unexpected summary failure notice: %q", got)
	}
}

func TestGroupSummaryTimeWindowAndRoast(t *testing.T) {
	previousConfig := base.Config
	base.Config = &base.Configuration{Admin: 1}
	t.Cleanup(func() { base.Config = previousConfig })
	var clock atomic.Int64
	start := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	clock.Store(start.Unix())
	captured := make(chan []summaryMessage, 2)
	plugin := newTestGroupSummary(t, t.TempDir(), &clock, captured)
	send := make(chan summaryCall, 10)
	session := bot.Session{Ctx: t.Context(), API: &summaryAPI{calls: send}}
	plugin.Start(session)
	defer plugin.Stop()
	plugin.ReceiveMessage(summaryCommand(100, 2, "enable"), session)
	if action := summaryAction(t, send); !strings.Contains(summaryReplyText(action), "仅管理员") {
		t.Fatalf("non-admin enable = %#v", action)
	}
	plugin.ReceiveMessage(summaryCommand(100, 1, "enable"), session)
	if action := summaryAction(t, send); !strings.Contains(summaryReplyText(action), "已开启") {
		t.Fatalf("admin enable = %#v", action)
	}
	select {
	case action := <-send:
		t.Fatalf("unexpected automatic action: %v", action)
	default:
	}
	plugin.ReceiveMessage(summaryCommand(100, 2, "1h"), session)
	expectSummaryStarted(t, send)
	request := summaryAction(t, send)
	old := historyMessage(100, 1, start.Add(-time.Hour-time.Second).Unix(), "太早")
	boundary := historyMessage(100, 2, start.Add(-time.Hour).Unix(), "边界话题")
	boundary.Segments = append(boundary.Segments,
		bot.Segment{Type: "image", URI: "https://example.com/chat.jpg"},
		bot.Text("关键内容"))
	inside := historyMessage(100, 3, start.Add(-time.Minute).Unix(), "近期话题")
	imageOnly := historyMessage(100, 6, start.Add(-2*time.Minute).Unix(), "")
	imageOnly.Segments = []bot.Segment{{Type: "image", URI: "https://example.com/only.png"}}
	command := historyMessage(100, 4, start.Add(-30*time.Second).Unix(), "/sum 1h")
	future := historyMessage(100, 5, start.Add(time.Second).Unix(), "未来话题")
	replyHistory(t, request, []bot.Message{old, boundary, imageOnly, inside, command, future})
	lines := <-captured
	if len(lines) != 2 || lines[0].ID != 2 || lines[0].Content != "边界话题 关键内容" || lines[1].ID != 3 || lines[1].Content != "近期话题" {
		t.Fatalf("AI input = %#v", lines)
	}
	action := summaryAction(t, send)
	contents := summaryForwardContents(t, action)
	if contents[0].Type != "text" {
		t.Errorf("header type = %q", contents[0].Type)
	}
	header := contents[0].Text
	if !strings.HasPrefix(header, "(已深度思考 12.3 秒)\n[gemini-4-helium] [medium]\n") || !strings.Contains(header, "2026-09-23 19:00 - 2026-09-23 19:59") || !strings.Contains(header, "共 2 条消息（北京时间 UTC+8）") {
		t.Errorf("header = %q", header)
	}
	if contents[1].Type != "text" || contents[1].Text != "*话题：测试*" {
		t.Errorf("summary = %#v", contents[1])
	}
	if contents[2].Type != "text" || contents[2].Text != "AI 锐评：**大家**讨论得很认真。转头又跑题了！" {
		t.Errorf("roast = %#v", contents[2])
	}
	waitSummaryIdle(t, plugin, 100)
	plugin.ReceiveMessage(summaryCommand(100, 3, "1h"), session)
	if action := summaryAction(t, send); !strings.Contains(summaryReplyText(action), "每小时") {
		t.Fatalf("group cooldown = %#v", action)
	}
}

func TestGroupSummaryCountAndCooldownPersistence(t *testing.T) {
	previousConfig := base.Config
	base.Config = &base.Configuration{Admin: 1}
	t.Cleanup(func() { base.Config = previousConfig })
	var clock atomic.Int64
	start := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	clock.Store(start.Unix())
	dir := t.TempDir()
	captured := make(chan []summaryMessage, 3)
	plugin := newTestGroupSummary(t, dir, &clock, captured)
	send := make(chan summaryCall, 10)
	session := bot.Session{Ctx: t.Context(), API: &summaryAPI{calls: send}}
	plugin.Start(session)
	plugin.ReceiveMessage(summaryCommand(200, 1, "enable"), session)
	summaryAction(t, send)
	plugin.ReceiveMessage(summaryCommand(200, 2, "25"), session)
	expectSummaryStarted(t, send)
	request := summaryAction(t, send)
	messages := make([]bot.Message, 30)
	for i := range messages {
		messages[i] = historyMessage(200, int64(i+1), start.Add(-time.Duration(30-i)*time.Minute).Unix(), "消息")
	}
	replyHistory(t, request, messages)
	lines := <-captured
	if len(lines) != 25 || lines[0].ID != 6 || lines[24].ID != 30 {
		t.Fatalf("count selection = %#v", lines)
	}
	summaryAction(t, send)
	waitSummaryIdle(t, plugin, 200)
	if err := plugin.Stop(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "summary.db")); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("database permissions = %v, err = %v", info, err)
	}
	reopened := newTestGroupSummary(t, dir, &clock, captured)
	defer reopened.Stop()
	reopened.Start(session)
	reopened.ReceiveMessage(summaryCommand(200, 3, "25"), session)
	if action := summaryAction(t, send); !strings.Contains(summaryReplyText(action), "每小时") {
		t.Fatalf("cooldown after restart = %#v", action)
	}
	// The configured admin can request an overlapping range immediately.
	reopened.ReceiveMessage(summaryCommand(200, 1, "25"), session)
	expectSummaryStarted(t, send)
	request = summaryAction(t, send)
	replyHistory(t, request, messages)
	if lines = <-captured; len(lines) != 25 {
		t.Fatalf("admin AI input count = %d", len(lines))
	}
	summaryAction(t, send)
	waitSummaryIdle(t, reopened, 200)
	clock.Store(start.Add(time.Hour).Unix())
	reopened.ReceiveMessage(summaryCommand(200, 3, "25"), session)
	expectSummaryStarted(t, send)
	if action := summaryAction(t, send); action.page == nil {
		t.Fatalf("cooldown expiry = %#v", action)
	}
}

func TestGroupSummaryPaginatesCount(t *testing.T) {
	previousConfig := base.Config
	base.Config = &base.Configuration{Admin: 1}
	t.Cleanup(func() { base.Config = previousConfig })
	var clock atomic.Int64
	start := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	clock.Store(start.Unix())
	captured := make(chan []summaryMessage, 1)
	plugin := newTestGroupSummary(t, t.TempDir(), &clock, captured)
	send := make(chan summaryCall, 10)
	session := bot.Session{Ctx: t.Context(), API: &summaryAPI{calls: send}}
	plugin.Start(session)
	defer plugin.Stop()
	plugin.ReceiveMessage(summaryCommand(400, 1, "enable"), session)
	summaryAction(t, send)
	plugin.ReceiveMessage(summaryCommand(400, 1, "50"), session)
	expectSummaryStarted(t, send)
	first := summaryAction(t, send)
	// A short page with a cursor can occur after recalls.
	newest := make([]bot.Message, 20)
	for i := range newest {
		newest[i] = historyMessage(400, int64(i+31), start.Add(-time.Duration(200-i)*time.Second).Unix(), "新消息")
	}
	replyHistory(t, first, newest, 30)
	next := summaryAction(t, send)
	if next.cursor != 30 {
		t.Fatalf("pagination cursor = %d, want 30", next.cursor)
	}
	older := make([]bot.Message, 30)
	for i := range older {
		older[i] = historyMessage(400, int64(i+1), start.Add(-time.Duration(300-i)*time.Second).Unix(), "旧消息")
	}
	replyHistory(t, next, older)
	select {
	case lines := <-captured:
		if len(lines) != 50 || lines[0].ID != 1 || lines[49].ID != 50 {
			t.Fatalf("paginated input count = %d", len(lines))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("paginated summary did not start")
	}
	summaryForwardContents(t, summaryAction(t, send))
}

func TestGroupSummaryMigratesOldState(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "summary.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE group_summary_groups (group_id INTEGER PRIMARY KEY, enabled INTEGER NOT NULL, generation INTEGER NOT NULL, next_at INTEGER NOT NULL, last_manual_at INTEGER NOT NULL, since_at INTEGER NOT NULL, cursor_id INTEGER NOT NULL)`,
		`CREATE TABLE group_summary_messages (id INTEGER PRIMARY KEY, content TEXT)`,
		`INSERT INTO group_summary_groups VALUES (500, 1, 1, 0, 123, 0, 0)`,
		`INSERT INTO group_summary_messages VALUES (1, 'old private chat')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	plugin, err := newGroupSummary(dir, summaryModel{}, nil, func(context.Context, []summaryMessage) (summaryResult, error) {
		return summaryResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer plugin.Stop()
	var tableCount int
	if err := plugin.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'group_summary_messages'`).Scan(&tableCount); err != nil || tableCount != 0 {
		t.Fatalf("old message table count = %d, err = %v", tableCount, err)
	}
	plugin.mu.Lock()
	state, err := plugin.stateLocked(500)
	plugin.mu.Unlock()
	if err != nil || !state.enabled || state.lastManual != 123 {
		t.Fatalf("migrated state = %#v, err = %v", state, err)
	}
	var columnCount int
	if err := plugin.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('group_summary_groups')`).Scan(&columnCount); err != nil || columnCount != 3 {
		t.Fatalf("state column count = %d, err = %v", columnCount, err)
	}
}

func TestGroupSummaryDisableCancelsHistory(t *testing.T) {
	previousConfig := base.Config
	base.Config = &base.Configuration{Admin: 1}
	t.Cleanup(func() { base.Config = previousConfig })
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	captured := make(chan []summaryMessage, 1)
	plugin := newTestGroupSummary(t, t.TempDir(), &clock, captured)
	send := make(chan summaryCall, 10)
	session := bot.Session{Ctx: t.Context(), API: &summaryAPI{calls: send}}
	plugin.Start(session)
	defer plugin.Stop()
	plugin.ReceiveMessage(summaryCommand(600, 1, "enable"), session)
	summaryAction(t, send)
	plugin.ReceiveMessage(summaryCommand(600, 1, "1h"), session)
	expectSummaryStarted(t, send)
	request := summaryAction(t, send)
	plugin.ReceiveMessage(summaryCommand(600, 1, "disable"), session)
	summaryAction(t, send)
	select {
	case <-request.canceled:
	case <-time.After(time.Second):
		t.Fatal("history request not canceled")
	}
	plugin.jobs.Wait()
	select {
	case <-captured:
		t.Fatal("disabled group reached AI")
	case action := <-send:
		t.Fatalf("disabled group sent action: %v", action)
	default:
	}
}

func TestGroupSummaryTranscriptAndRoastLimit(t *testing.T) {
	at := time.Date(2026, 9, 23, 12, 34, 0, 0, time.UTC)
	got := formatGroupTranscript([]summaryMessage{{Time: at, Name: "群名片", Content: "第一行\n第二行"}})
	want := "[2026-09-23 20:34] 群名片: 第一行 第二行\n"
	if got != want {
		t.Fatalf("transcript = %q, want %q", got, want)
	}
	if nextDay := formatGroupSummaryTime(time.Date(2026, 9, 23, 20, 0, 0, 0, time.UTC)); nextDay != "2026-09-24 04:00" {
		t.Fatalf("next-day China time = %q", nextDay)
	}
	if got := trimRoastSentences("一句。二句！三句？四句。"); got != "一句。二句！三句？" {
		t.Fatalf("roast = %q", got)
	}
	if got := trimRoastSentences("**一句。**\n\n二句！"); got != "**一句。**\n\n二句！" {
		t.Fatalf("roast markdown = %q", got)
	}
}

func TestSimplifySummaryMarkdown(t *testing.T) {
	input := "### 1. 《鸣潮》日常任务机制\n\n- **初四来福**：提到《鸣潮》的日常任务可以不做。\n# 已是单个标题\n*已有强调*"
	want := "# 1. 《鸣潮》日常任务机制\n\n- *初四来福*：提到《鸣潮》的日常任务可以不做。\n# 已是单个标题\n*已有强调*"
	if got := simplifySummaryMarkdown(input); got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestGroupSummaryPlainTextIgnoresNonText(t *testing.T) {
	segments := []bot.Segment{
		bot.Text("先看这张"),
		{Type: "image", URI: "https://example.com/a.jpg"},
		{Type: "face", URI: "1"},
		{Type: "image", URI: "https://example.com/emoji.gif"},
		{Type: "video", URI: "https://example.com/video.mp4"},
		{Type: "file", URI: "https://example.com/file.pdf"},
		{Type: "record", URI: "https://example.com/voice.amr"},
		{Type: "image", URI: "/local/path"},
		{Type: "image", URI: "base64://not-a-link"},
	}
	want := "先看这张"
	if got := summaryPlainText(segments); got != want {
		t.Fatalf("chat content = %q, want %q", got, want)
	}
	if got := summaryPlainText(segments[1:2]); got != "" {
		t.Fatalf("image-only content = %q", got)
	}
}

func TestSummaryCapacityAndTextLimit(t *testing.T) {
	const nextGroup = groupSummaryMaxJobs + 1
	cfg := useChatTestConfig(t)
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	g := newTestGroupSummary(t, t.TempDir(), &clock, make(chan []summaryMessage, 3))
	calls := make(chan summaryCall, 15)
	session := bot.Session{Ctx: t.Context(), API: &summaryAPI{calls: calls}}
	g.Start(session)
	defer g.Stop()
	for id := int64(1); id <= nextGroup; id++ {
		g.ReceiveMessage(summaryCommand(id, cfg.Admin, "enable"), session)
		summaryAction(t, calls)
	}
	var first summaryCall
	for id := int64(1); id <= groupSummaryMaxJobs; id++ {
		g.ReceiveMessage(summaryCommand(id, 2, "1h"), session)
		expectSummaryStarted(t, calls)
		fetch := summaryAction(t, calls)
		if id == 1 {
			first = fetch
		}
	}
	g.ReceiveMessage(summaryCommand(nextGroup, 2, "1h"), session)
	if !strings.Contains(summaryReplyText(summaryAction(t, calls)), "已满") {
		t.Fatal("capacity not enforced")
	}
	replyHistory(t, first, []bot.Message{historyMessage(1, 7, clock.Load(), strings.Repeat("x", groupSummaryMaxBytes))})
	if !strings.Contains(summaryReplyText(summaryAction(t, calls)), "过长") {
		t.Fatal("text budget not enforced")
	}
	waitSummaryIdle(t, g, 1)
	g.ReceiveMessage(summaryCommand(nextGroup, 2, "1h"), session)
	expectSummaryStarted(t, calls)
	g.mu.Lock()
	_, ok := g.inFlight[nextGroup].ctx.Deadline()
	g.mu.Unlock()
	if !ok {
		t.Fatal("whole job has no deadline")
	}
}

func testSummaryChatAIConfig() *base.Configuration {
	cfg := &base.Configuration{Admin: 1}
	chat := &cfg.Plugins.ChatAI
	chat.Gemini.Enable = true
	chat.Gemini.ArgsMap = map[string]string{"flash": "/gh", "pro": "/gn", "image": "/gi"}
	chat.Gemini.APIKey = "gemini-key"
	chat.Gemini.ReasoningEffort.Flash = "medium"
	chat.Gemini.ReasoningEffort.Pro = "high"
	chat.Grok.Enable = true
	chat.Grok.Args = []string{"/gr"}
	chat.Grok.APIKey = "grok-key"
	chat.Grok.ReasoningEffort = "low"
	chat.ChatGPT.Enable = true
	chat.ChatGPT.Args = []string{"/c"}
	chat.ChatGPT.Model = "gpt-4o-mini"
	chat.ChatGPT.APIKey = "openai-key"
	chat.QWen.Enable = true
	chat.QWen.Args = []string{"/q"}
	chat.QWen.Model = "qwen-max"
	chat.QWen.APIKey = "qwen-key"
	chat.Github.Enable = true
	chat.Github.ArgsMap = map[string]string{"4o": "/4o", "r1": "/r1"}
	chat.Github.Token = "gh-token"
	return cfg
}

func TestResolveGroupSummaryModel(t *testing.T) {
	for _, valid := range []struct {
		arg       string
		wantLabel string
	}{
		{"/gh", "[gemini-4-helium] [medium]"},
		{"/gh minimal", "[gemini-4-helium] [minimal]"},
		{"/gn", "[gemini-4-neon] [high]"},
		{"/gn xhigh", "[gemini-4-neon] [xhigh]"},
		{"/gr", "[grok-4.7-latest] [low]"},
		{"/gr high", "[grok-4.7-latest] [high]"},
		{"/c", "[gpt-4o-mini]"},
		{"/q", "[qwen-max]"},
		{"/4o", "[gpt-4o]"},
		{"/r1", "[DeepSeek-R1]"},
	} {
		t.Run("valid_"+valid.arg, func(t *testing.T) {
			model, err := resolveGroupSummaryModel(valid.arg, testSummaryChatAIConfig())
			if err != nil || model.complete == nil || model.label != valid.wantLabel {
				t.Fatalf("resolveGroupSummaryModel(%q) = label:%q complete:%v err:%v, want label %q", valid.arg, model.label, model.complete != nil, err, valid.wantLabel)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		arg      string
		mutate   func(*base.Configuration)
		wantPart string
	}{
		{"empty", "", nil, "empty"},
		{"unknown command", "/unknown", nil, "unknown"},
		{"raw model name", "gemini-3.8-flash", nil, "unknown"},
		{"too many args", "/gh low extra", nil, "too many"},
		{"gemini image model", "/gi", nil, "image model"},
		{"gemini pro minimal", "/gn minimal", nil, "unsupported Gemini effort"},
		{"gemini invalid effort", "/gh bogus", nil, "unsupported Gemini effort"},
		{"gemini disabled", "/gh", func(c *base.Configuration) { c.Plugins.ChatAI.Gemini.Enable = false }, "disabled"},
		{"gemini missing key", "/gh", func(c *base.Configuration) { c.Plugins.ChatAI.Gemini.APIKey = "" }, "apiKey is empty"},
		{"grok invalid effort", "/gr minimal", nil, "unsupported Grok effort"},
		{"grok disabled", "/gr", func(c *base.Configuration) { c.Plugins.ChatAI.Grok.Enable = false }, "disabled"},
		{"grok missing key", "/gr", func(c *base.Configuration) { c.Plugins.ChatAI.Grok.APIKey = "" }, "apiKey is empty"},
		{"chatgpt extra effort", "/c high", nil, "does not accept effort"},
		{"chatgpt disabled", "/c", func(c *base.Configuration) { c.Plugins.ChatAI.ChatGPT.Enable = false }, "disabled"},
		{"qwen missing key", "/q", func(c *base.Configuration) { c.Plugins.ChatAI.QWen.APIKey = "" }, "apiKey or model is empty"},
		{"github missing token", "/4o", func(c *base.Configuration) { c.Plugins.ChatAI.Github.Token = "" }, "token is empty"},
	} {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			cfg := testSummaryChatAIConfig()
			if tc.mutate != nil {
				tc.mutate(cfg)
			}
			model, err := resolveGroupSummaryModel(tc.arg, cfg)
			if model.complete != nil || !errors.Is(err, errInvalidSummaryModel) || !strings.Contains(err.Error(), tc.wantPart) {
				t.Fatalf("resolveGroupSummaryModel(%q) = %v, %v; want %q", tc.arg, model.complete != nil, err, tc.wantPart)
			}
		})
	}
}

func TestGroupSummaryModelArgGrokAndFailureHandling(t *testing.T) {
	previousConfig := base.Config
	previousTransport := essentials.HTTPClient.Transport
	t.Cleanup(func() {
		base.Config = previousConfig
		essentials.HTTPClient.Transport = previousTransport
	})

	cfg := testSummaryChatAIConfig()
	base.Config = cfg

	var callCount atomic.Int32
	var shouldFail atomic.Bool
	essentials.HTTPClient.Transport = summaryRoundTripper(func(r *http.Request) (*http.Response, error) {
		callCount.Add(1)
		if r.URL.String() != "https://api.grok.com/v1/responses" {
			t.Errorf("unexpected URL: %s", r.URL.String())
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode grok request: %v", err)
		}
		if req["model"] != "grok-4.7-latest" {
			t.Errorf("grok model = %v", req["model"])
		}
		if _, hasTools := req["tools"]; hasTools {
			t.Errorf("group summary should not enable Grok tools: %v", req["tools"])
		}
		reasoning, _ := req["reasoning"].(map[string]any)
		if reasoning["effort"] != "high" {
			t.Errorf("grok effort = %v, want high", reasoning["effort"])
		}
		if shouldFail.Load() {
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("upstream error")),
			}, nil
		}
		text := "话题总结正文"
		if callCount.Load() == 2 {
			text = "这是一条犀利锐评。"
		}
		body := `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}]}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})

	dir := t.TempDir()
	model, modelErr := resolveGroupSummaryModel("/gr high", cfg)
	if modelErr != nil {
		t.Fatal(modelErr)
	}
	plugin, err := newGroupSummary(dir, model, modelErr, nil)
	if err != nil {
		t.Fatal(err)
	}
	send := make(chan summaryCall, 10)
	session := bot.Session{Ctx: t.Context(), API: &summaryAPI{calls: send}}
	plugin.Start(session)
	plugin.ReceiveMessage(summaryCommand(700, 1, "enable"), session)
	summaryAction(t, send)

	// Successful Grok summary + roast.
	plugin.ReceiveMessage(summaryCommand(700, 1, "1h"), session)
	expectSummaryStarted(t, send)
	replyHistory(t, summaryAction(t, send), []bot.Message{historyMessage(700, 1, time.Now().Unix()-60, "聊聊新版本")})
	contents := summaryForwardContents(t, summaryAction(t, send))
	if !strings.Contains(contents[0].Text, "\n[grok-4.7-latest] [high]\n本次总结消息时间段为 ") {
		t.Fatalf("unexpected Grok summary header: %q", contents[0].Text)
	}
	if contents[1].Text != "话题总结正文" || contents[2].Text != "AI 锐评：这是一条犀利锐评。" {
		t.Fatalf("unexpected Grok summary output: %#v", contents)
	}
	waitSummaryIdle(t, plugin, 700)

	// Upstream model failure reports a clear failure notice.
	shouldFail.Store(true)
	plugin.ReceiveMessage(summaryCommand(700, 1, "1h"), session)
	expectSummaryStarted(t, send)
	replyHistory(t, summaryAction(t, send), []bot.Message{historyMessage(700, 2, time.Now().Unix()-30, "再聊一次")})
	if got := summaryReplyText(summaryAction(t, send)); got != "群总结生成失败，请稍后重试" {
		t.Fatalf("unexpected model failure reply: %q", got)
	}
	waitSummaryIdle(t, plugin, 700)
	if err := plugin.Stop(); err != nil {
		t.Fatal(err)
	}

	// Reopening the same DB with an invalid modelArg rejects both enable (new group)
	// and manual trigger (already-enabled group) without fetching history.
	badModel, badErr := resolveGroupSummaryModel("/gi", cfg)
	if !errors.Is(badErr, errInvalidSummaryModel) {
		t.Fatalf("expected invalid model error for /gi, got %v", badErr)
	}
	reopened, err := newGroupSummary(dir, badModel, badErr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Stop()
	reopened.Start(session)
	reopened.ReceiveMessage(summaryCommand(701, 1, "enable"), session)
	if got := summaryReplyText(summaryAction(t, send)); got != groupSummaryModelConfigMessage {
		t.Fatalf("invalid model enable reply = %q", got)
	}
	reopened.ReceiveMessage(summaryCommand(700, 1, "1h"), session)
	if got := summaryReplyText(summaryAction(t, send)); got != groupSummaryModelConfigMessage {
		t.Fatalf("invalid model trigger reply = %q", got)
	}
}

func TestGroupSummaryReactionFailureDoesNotBlockSummary(t *testing.T) {
	previousConfig := base.Config
	base.Config = &base.Configuration{Admin: 1}
	t.Cleanup(func() { base.Config = previousConfig })
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	captured := make(chan []summaryMessage, 1)
	plugin := newTestGroupSummary(t, t.TempDir(), &clock, captured)
	send := make(chan summaryCall, 10)
	session := bot.Session{Ctx: t.Context(), API: &summaryAPI{calls: send, reactErr: errors.New("reaction rejected")}}
	plugin.Start(session)
	defer plugin.Stop()
	plugin.ReceiveMessage(summaryCommand(800, 1, "enable"), session)
	summaryAction(t, send)
	plugin.ReceiveMessage(summaryCommand(800, 1, "1h"), session)
	expectSummaryStarted(t, send)
	replyHistory(t, summaryAction(t, send), []bot.Message{historyMessage(800, 1, clock.Load()-60, "正常总结")})
	<-captured
	contents := summaryForwardContents(t, summaryAction(t, send))
	if contents[1].Text != "*话题：测试*" {
		t.Fatalf("unexpected summary after failed reaction: %#v", contents)
	}
}

type summaryRoundTripper func(*http.Request) (*http.Response, error)

func (f summaryRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
