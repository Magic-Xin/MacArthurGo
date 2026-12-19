package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	chart "github.com/wcharczuk/go-chart/v2"
)

const (
	staticsDateLayout = "2006-01-02"
	defaultDataDir    = "data/statics"
)

type Statics struct {
	store *staticsStore
}

func registerStatics() error {
	cfg := base.Config.Plugins.Statics
	statics := &Statics{}
	if cfg.Enable {
		store, err := newStaticsStore(cfg.DataDir, cfg.RetentionDays)
		if err != nil {
			log.Printf("statics store init error: %v", err)
		} else {
			statics.store = store
		}
	}

	plugin := &essentials.Plugin{
		Name:    "群聊统计",
		Enabled: cfg.Enable,
		Handler: statics,
	}
	return essentials.Register(plugin)
}

func (s *Statics) Start(send bot.Session) {
	if s.store != nil {
		s.store.startAutoFlush(send.Ctx)
	}
}

func (s *Statics) Stop() error {
	if s.store == nil {
		return nil
	}
	s.store.flushWG.Wait()
	return errors.Join(s.store.flush(), s.store.db.Close())
}

func (s *Statics) ReceiveMessage(m *bot.Message, send bot.Session) {
	if render := s.PrepareMessage(m, send, false); render != nil {
		render()
	}
}

// Count in arrival order and capture the requested hour totals before rendering.
func (s *Statics) PrepareMessage(m *bot.Message, send bot.Session, full bool) func() {
	if m == nil || m.Scene != bot.Group || m.GroupID == 0 {
		return nil
	}
	if s.store != nil {
		at := time.Unix(m.Time, 0)
		s.store.incrementMessage(at.Format(staticsDateLayout), m.GroupID, at.Hour())
	}
	if m.Command == "" {
		return nil
	}
	label, ok := essentials.CheckArgumentMap(m.Command, base.Config.Plugins.Statics.ChartArgsMap)
	if !ok {
		return nil
	}
	if s.store == nil {
		send.Reply(m, bot.Text("群聊统计模块尚未完成初始化"))
		return nil
	}
	if full {
		send.Reply(m, bot.Text("统计图生成任务已满，请稍后重试。"))
		return nil
	}
	dateKey := resolveDateKey(label)
	counts := s.store.getHourly(dateKey, m.GroupID)
	return func() { s.respondWithChart(m, label, dateKey, counts, send) }
}

func (s *Statics) respondWithChart(messageStruct *bot.Message, label, dateKey string, counts hourlyCounts, send bot.Session) {
	var total int64
	for _, c := range counts {
		total += c
	}
	if total == 0 {
		simple := fmt.Sprintf("%s暂无发言数据", describeDay(label))
		send.Reply(messageStruct, bot.Text(simple))
		return
	}

	img, err := s.renderLineChart(dateKey, counts)
	if err != nil {
		log.Printf("statics chart render error: %v", err)
		send.Reply(messageStruct, bot.Text("生成折线图失败，请稍后再试"))
		return
	}

	msg := fmt.Sprintf("%s发言折线图（%s），总计 %d 条", describeDay(label), dateKey, total)
	arr := buildImageArray(img)
	send.Reply(messageStruct, append([]bot.Segment{bot.Text(msg)}, arr...)...)
}

func (s *Statics) renderLineChart(dateKey string, counts [24]int64) ([]byte, error) {
	cfg := base.Config.Plugins.Statics.Chart
	width := cfg.Width
	if width <= 0 {
		width = 900
	}
	height := cfg.Height
	if height <= 0 {
		height = 520
	}

	xValues := make([]float64, 24)
	yValues := make([]float64, 24)
	var maxValue float64
	for i := 0; i < 24; i++ {
		xValues[i] = float64(i)
		yValues[i] = float64(counts[i])
		if yValues[i] > maxValue {
			maxValue = yValues[i]
		}
	}

	graph := chart.Chart{
		Width:  width,
		Height: height,
		Background: chart.Style{
			Padding: chart.Box{Top: 50, Left: 40, Right: 20, Bottom: 40},
		},
		XAxis: chart.XAxis{
			Name: "小时",
			ValueFormatter: func(v interface{}) string {
				value, ok := v.(float64)
				if !ok {
					return ""
				}
				h := int(math.Round(value))
				if h < 0 {
					h = 0
				}
				if h > 23 {
					h = 23
				}
				return fmt.Sprintf("%02d:00", h)
			},
		},
		YAxis: chart.YAxis{
			Name: "消息条数",
		},
		Series: []chart.Series{
			chart.ContinuousSeries{
				Name:    dateKey,
				XValues: xValues,
				YValues: yValues,
				Style: chart.Style{
					StrokeColor: chart.ColorBlue,
					StrokeWidth: 3,
					FillColor:   chart.ColorBlue.WithAlpha(50),
				},
			},
		},
	}

	if maxValue == 0 {
		maxValue = 1
	}
	graph.YAxis.Range = &chart.ContinuousRange{Min: 0, Max: math.Ceil(maxValue*1.15 + 1)}
	graph.Elements = []chart.Renderable{chart.Legend(&graph)}

	var buf bytes.Buffer
	if err := graph.Render(chart.PNG, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func resolveDateKey(label string) string {
	now := time.Now()
	if isYesterdayLabel(label) {
		return now.AddDate(0, 0, -1).Format(staticsDateLayout)
	}
	return now.Format(staticsDateLayout)
}

func describeDay(label string) string {
	if isYesterdayLabel(label) {
		return "昨日"
	}
	return "今日"
}

func isYesterdayLabel(label string) bool {
	lower := strings.ToLower(strings.TrimSpace(label))
	if lower == "yesterday" || lower == "y" || lower == "-1" || strings.Contains(lower, "yesterday") {
		return true
	}
	return strings.Contains(label, "昨")
}

func buildImageArray(img []byte) []bot.Segment {
	encoded := "base64://" + base64.StdEncoding.EncodeToString(img)
	return []bot.Segment{bot.Image(encoded)}
}
