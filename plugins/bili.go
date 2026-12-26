package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/internal/urlmatch"
	"MacArthurGo/plugins/essentials"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

type Bili struct {
	videos      singleflight.Group
	AiSummarize *AISummarize
}

type BiliLogin struct {
	Cookies        []*http.Cookie
	RefreshToken   string
	TimeStamp      int64
	PendingConfirm string `json:",omitempty"`
}

type AISummarize struct {
	loggingIn        atomic.Bool
	loginMu          sync.RWMutex
	lastLoginCheck   time.Time
	Enabled          bool
	GroupForward     bool
	LoginInfo        *BiliLogin
	checkLogin       chan struct{}
	lastInvalidCheck time.Time
	loginNotified    bool
}

type VideoData struct {
	Title        string
	Author       string
	SubmittedAt  int64
	ThumbnailUrl string
	Aid          string
	Bvid         string
	Cid          string
	Mid          string
	Playtime     string
	Danmaku      string
	Url          string
	Summary      string
}

type LiveData struct {
	Title        string
	User         string
	ThumbnailUrl string
	RoomId       string
	AreaName     string
	Status       string
	Url          string
}

func registerBili() error {
	login := BiliLogin{}
	aiSummarize := AISummarize{
		Enabled:      base.Config.Plugins.Bili.AiSummarize.Enable,
		GroupForward: base.Config.Plugins.Bili.AiSummarize.GroupForward,
		LoginInfo:    &login,
		checkLogin:   make(chan struct{}, 1),
	}
	bili := Bili{
		AiSummarize: &aiSummarize,
	}
	plugin := &essentials.Plugin{
		Name:    "B 站链接解析",
		Enabled: base.Config.Plugins.Bili.Enable,
		Handler: &bili,
	}

	bili.AiSummarize.LoadLoginInfo()
	return essentials.Register(plugin)
}

// Milky keeps mini-app cards outside PlainText. Read only the destination
// fields, never titles, descriptions or thumbnail URLs.
func biliMessageLink(m *bot.Message) string {
	type links struct {
		QQDocURL string `json:"qqdocurl"`
		JumpURL  string `json:"jumpUrl"`
		URL      string `json:"url"`
	}
	var markdown []string
	for _, segment := range m.Segments {
		if segment.Type == bot.MarkdownKind {
			// Keep Markdown out of command parsing and other plugins' plain text.
			markdown = append(markdown, segment.Text)
			continue
		}
		if segment.Type != bot.AppKind {
			continue
		}
		var card struct {
			Meta struct {
				Detail links `json:"detail_1"`
				News   links `json:"news"`
			} `json:"meta"`
		}
		if json.Unmarshal([]byte(segment.JSON), &card) != nil {
			continue
		}
		for _, entry := range []links{card.Meta.Detail, card.Meta.News} {
			for _, raw := range []string{entry.QQDocURL, entry.JumpURL, entry.URL} {
				if link, ok := urlmatch.BiliCardLink(strings.TrimSpace(raw)); ok {
					return link
				}
			}
		}
	}
	if len(markdown) > 0 {
		return m.PlainText + "\n" + strings.Join(markdown, "\n")
	}
	return m.PlainText
}

func (b *Bili) ReceiveMessage(messageStruct *bot.Message, send bot.Session) {
	if essentials.CheckArgumentArray(messageStruct.Command, []string{"/bili_login"}) && messageStruct.UserID == base.Config.Admin {
		if messageStruct.Scene != bot.Friend {
			send.Reply(messageStruct, bot.Text("请私聊使用 /bili_login"))
			return
		}
		b.AiSummarize.Login(messageStruct, send)
		return
	}

	rawMsg := biliMessageLink(messageStruct)
	if match := urlmatch.BiliShortLink(rawMsg); match != "" {
		replaceUrl := strings.ReplaceAll(match, "\\", "")
		if orgUrl := essentials.GetOriginUrl(send.Ctx, "https://"+replaceUrl); orgUrl != nil {
			rawMsg = *orgUrl
		}
	}

	if videoID, ok := urlmatch.BiliVideoID(rawMsg); ok {
		value, _, _ := b.videos.Do(videoID, func() (any, error) {
			video := b.getVideoData(send.Ctx, videoID)
			if video != nil {
				summary, lines := b.AiSummarize.Summarize(send.Ctx, video, true)
				if len(lines) > 0 {
					summary = "AI 视频总结：" + lines[0]
				}
				video.Summary = summary
			}
			return video, nil
		})
		if video := value.(*VideoData); video != nil {
			send.Reply(messageStruct, video.Segments()...)
		}
	} else if roomID, ok := urlmatch.BiliLiveRoomID(rawMsg); ok {
		if live := b.getLiveData(send.Ctx, roomID); live != nil {
			send.Reply(messageStruct, live.Segments()...)
		}
	}
}

func (b *Bili) getVideoData(ctx context.Context, vid string) *VideoData {
	const api = "https://api.bilibili.com/x/web-interface/view?"

	var reqUrl string
	if strings.HasPrefix(vid, "BV") {
		reqUrl = api + "bvid=" + vid
	} else {
		reqUrl = api + "aid=" + vid[2:]
	}
	type video struct {
		Title, Pic, Bvid string
		Aid, Cid         int64
		SubmittedAt      int64 `json:"ctime"`
		Owner            struct {
			Name string
			Mid  int64
		}
		Stat struct{ View, Danmaku int64 }
	}
	v, err := fetchBiliAPI[video](ctx, reqUrl)
	if err != nil || v.Aid <= 0 || v.Title == "" {
		log.Printf("Video data missing or invalid: %v", err)
		return nil
	}
	return &VideoData{
		Title: v.Title, Author: v.Owner.Name, SubmittedAt: v.SubmittedAt, ThumbnailUrl: v.Pic,
		Aid: strconv.FormatInt(v.Aid, 10), Bvid: v.Bvid,
		Cid: strconv.FormatInt(v.Cid, 10), Mid: strconv.FormatInt(v.Owner.Mid, 10),
		Playtime: b.iToS(v.Stat.View), Danmaku: b.iToS(v.Stat.Danmaku),
		Url: "https://www.bilibili.com/video/" + vid,
	}
}

func (*Bili) iToS(i int64) string {
	if i >= 10000 {
		return fmt.Sprintf("%.1f万", float64(i)/10000)
	}
	return fmt.Sprintf("%d", i)
}

func (b *Bili) getLiveData(ctx context.Context, roomID string) *LiveData {
	return b.getLiveDataFromAPI(ctx, roomID, "https://api.live.bilibili.com")
}

type biliAPIResponse[T any] struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    T      `json:"data"`
}

type biliRoomInfo struct {
	UID            int64  `json:"uid"`
	RoomID         int64  `json:"room_id"`
	ShortID        int64  `json:"short_id"`
	Title          string `json:"title"`
	Keyframe       string `json:"keyframe"`
	AreaName       string `json:"area_name"`
	ParentAreaName string `json:"parent_area_name"`
	LiveStatus     int    `json:"live_status"`
	Online         int64  `json:"online"`
}

type biliMasterInfo struct {
	Info struct {
		Name string `json:"uname"`
	} `json:"info"`
}

func fetchBiliAPI[T any](ctx context.Context, endpoint string) (T, error) {
	var result biliAPIResponse[T]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return result.Data, err
	}
	req.Header.Set("User-Agent", "MacArthurGo/2.0")
	resp, err := essentials.HTTPClient.Do(req)
	if err != nil {
		return result.Data, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return result.Data, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result); err != nil {
		return result.Data, err
	}
	if result.Code != 0 {
		return result.Data, fmt.Errorf("Bilibili code %d: %s", result.Code, result.Message)
	}
	return result.Data, nil
}

func (b *Bili) getLiveDataFromAPI(ctx context.Context, roomID, apiBase string) *LiveData {
	room, err := fetchBiliAPI[biliRoomInfo](ctx, apiBase+"/room/v1/Room/get_info?room_id="+url.QueryEscape(roomID))
	if err != nil {
		log.Printf("Live room parser error: %v", err)
		return nil
	}
	if room.RoomID == 0 || room.Title == "" {
		log.Printf("Live room parser error: incomplete room data for %s", roomID)
		return nil
	}

	data := &LiveData{Title: room.Title, ThumbnailUrl: room.Keyframe}
	if room.UID != 0 {
		master, err := fetchBiliAPI[biliMasterInfo](ctx, apiBase+"/live_user/v1/Master/info?uid="+strconv.FormatInt(room.UID, 10))
		if err != nil {
			log.Printf("Live master parser error: %v", err)
		} else {
			data.User = master.Info.Name
		}
	}

	if room.ShortID != 0 {
		data.RoomId = fmt.Sprintf("短号: %d", room.ShortID)
		data.Url = "https://live.bilibili.com/" + strconv.FormatInt(room.ShortID, 10)
	} else {
		data.RoomId = fmt.Sprintf("房间号: %d", room.RoomID)
		data.Url = "https://live.bilibili.com/" + strconv.FormatInt(room.RoomID, 10)
	}
	data.AreaName = room.AreaName
	if room.AreaName == "" {
		data.AreaName = room.ParentAreaName
	} else if room.ParentAreaName != "" && room.ParentAreaName != room.AreaName {
		data.AreaName = room.ParentAreaName + "-" + room.AreaName
	}
	if room.LiveStatus == 1 {
		data.Status = "直播中\t" + b.iToS(room.Online) + "人气"
	} else {
		data.Status = "未开播"
	}
	return data
}

func (a *AISummarize) Login(messageStruct *bot.Message, send bot.Session) {
	if !a.loggingIn.CompareAndSwap(false, true) {
		send.Reply(messageStruct, bot.Text("正在登录或更新 B 站凭据，请稍后再试"))
		return
	}
	defer a.loggingIn.Store(false)
	const genQr = "https://passport.bilibili.com/x/passport-login/web/qrcode/generate"
	const login = "https://passport.bilibili.com/x/passport-login/web/qrcode/poll"

	type qr struct {
		URL string
		Key string `json:"qrcode_key"`
	}
	ctx, cancel := context.WithTimeout(send.Ctx, 3*time.Minute)
	defer cancel()
	code, err := fetchBiliAPI[qr](ctx, genQr)
	if err != nil || code.Key == "" || code.URL == "" {
		send.Send(messageStruct, bot.Text("无法获取登录二维码"))
		return
	}
	if _, err := send.Send(messageStruct, bot.Text(code.URL)); err != nil {
		return
	}
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, login+"?qrcode_key="+url.QueryEscape(code.Key), nil)
		if err != nil {
			return
		}
		resp, err := essentials.HTTPClient.Do(req)
		if err != nil {
			return
		}
		var status biliAPIResponse[struct {
			Code         *int
			RefreshToken string `json:"refresh_token"`
			Timestamp    int64
		}]
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&status)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || status.Code != 0 || status.Data.Code == nil {
			return
		}
		switch *status.Data.Code {
		case 0:
			if len(resp.Cookies()) == 0 {
				return
			}
			next := &BiliLogin{Cookies: resp.Cookies(), RefreshToken: status.Data.RefreshToken, TimeStamp: status.Data.Timestamp}
			if err := a.storeLogin(next); err != nil {
				log.Printf("Bili save login: %v", err)
				send.Send(messageStruct, bot.Text("无法保存 B 站登录信息，请检查文件权限后重试"))
				return
			}
			send.Send(messageStruct, bot.Text("登录成功"))
			return
		case 86038:
			send.Send(messageStruct, bot.Text("二维码已失效, 请重新获取"))
			return
		}
	}
}

// Only the active QR login or refresh may publish a new immutable snapshot.
func (a *AISummarize) storeLogin(next *BiliLogin) error {
	if next.cookie("SESSDATA") == "" {
		return errors.New("missing Bilibili session")
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := saveBiliLoginInfo("bili_info.dat", data); err != nil {
		return err
	}
	a.loginMu.Lock()
	a.LoginInfo = next
	a.lastLoginCheck = time.Time{}
	a.lastInvalidCheck = time.Time{}
	a.loginNotified = false
	a.loginMu.Unlock()
	return nil
}

func saveBiliLoginInfo(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".bili_info-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (a *AISummarize) LoadLoginInfo() {
	if err := os.Chmod("bili_info.dat", 0600); err != nil && !os.IsNotExist(err) {
		log.Printf("Bili Login Info Permission Error: %s", err)
		return
	}
	data, err := os.ReadFile("bili_info.dat")
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("Bili read login: %v", err)
		}
		return
	}
	var login BiliLogin
	if json.Unmarshal(data, &login) != nil || login.cookie("SESSDATA") == "" {
		log.Print("Bili: invalid or incomplete login file")
		return
	}
	a.LoginInfo = &login
}

func (a *AISummarize) Summarize(ctx context.Context, videoData *VideoData, sumOnly bool) (string, []string) {
	if !a.Enabled {
		return "", nil
	}

	if videoData == nil {
		return "获取视频信息失败", nil
	}

	const api = "https://api.bilibili.com/x/web-interface/view/conclusion/get?"
	params := url.Values{
		"aid":    {videoData.Aid},
		"bvid":   {videoData.Bvid},
		"cid":    {videoData.Cid},
		"up_mid": {videoData.Mid},
	}
	result, err := a.requireSummarize(ctx, api+params.Encode())
	if err != nil {
		log.Printf("Bili summary: %v", err)
		if errors.Is(err, errBiliSummaryTimeout) {
			return "", nil
		}
		return "获取视频 AI 总结失败", nil
	}
	dataCode := result.Code
	if dataCode == -1 {
		return "该视频可能内含敏感内容或其他异常，不支持 AI 总结", nil
	}
	if dataCode == 1 {
		switch result.Stid {
		case "":
			return "该视频未识别到语音，暂不支持 AI 总结", nil
		case "0":
			return "该视频正在 AI 总结等待队列，请稍后再试", nil
		default:
			return "由于未知问题，无法获得该视频的 AI 总结", nil
		}
	}
	res := result.Model
	if res == nil {
		return "该视频的 AI 总结摘要为空", nil
	}

	if sumOnly {
		return "", []string{res.Summary}
	}

	var sum []string
	if res.Summary != "" {
		sum = append(sum, fmt.Sprintf("摘要: %s\n", res.Summary))
	}
	if len(res.Outline) == 0 {
		return "", sum
	}

	for i, o := range res.Outline {
		contents := fmt.Sprintf("%d. %s\n\n", i+1, o.Title)
		for _, p := range o.PartOutline {
			contents += fmt.Sprintf("(%s) %s\n", a.timestampToString(p.TimeStamp), p.Content)
		}
		sum = append(sum, contents)
	}
	return "", sum
}

type biliConclusion struct {
	Code  int
	Stid  string
	Model *struct {
		Summary string
		Outline []struct {
			Title       string
			PartOutline []struct {
				TimeStamp int64
				Content   string
			} `json:"part_outline"`
		}
	} `json:"model_result"`
}

var errBiliSummaryTimeout = errors.New("B 站总结服务调用超时")

func (a *AISummarize) requireSummarize(ctx context.Context, endpoint string) (*biliConclusion, error) {
	result, err := a.requestSummary(ctx, endpoint, false)
	if !errors.Is(err, errBiliSummaryTimeout) {
		return result, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
		result, err = a.requestSummary(ctx, endpoint, true)
		if err != nil && !errors.Is(err, errBiliSummaryTimeout) {
			return nil, fmt.Errorf("%w，重试失败: %w", errBiliSummaryTimeout, err)
		}
		return result, err
	}
}

func (a *AISummarize) requestSummary(ctx context.Context, url string, retry bool) (*biliConclusion, error) {
	newUrlStr, err := signAndGenerateURL(ctx, url)
	if err != nil {
		log.Printf("Error: %s", err)
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", newUrlStr, nil)
	if err != nil {
		log.Printf("Error: %s", err)
		return nil, err
	}
	req.Header.Set("User-Agent", biliUserAgent)
	req.Header.Set("Referer", "https://www.bilibili.com/")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	req.Header.Set("Connection", "keep-alive")

	a.loginMu.RLock()
	login := a.LoginInfo
	a.loginMu.RUnlock()
	if login != nil {
		login.addCookies(req)
	}

	response, err := biliSessionClient().Do(req)
	if err != nil {
		log.Printf("Request failed: %s", err)
		return nil, err
	}
	defer response.Body.Close()
	var data biliAPIResponse[biliConclusion]
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&data); err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK || data.Code != 0 {
		reason := ""
		switch data.Code {
		case -101:
			a.requestLoginCheck(login)
			reason = ": 账号未登录，请管理员私聊 /bili_login"
		case -504:
			if !retry {
				return nil, errBiliSummaryTimeout
			}
			return nil, fmt.Errorf("Bilibili summary failed (HTTP %d, code %d): %w%s", response.StatusCode, data.Code, errBiliSummaryTimeout, a.checkSummaryLogin(ctx, login))
		}
		return nil, fmt.Errorf("Bilibili summary failed (HTTP %d, code %d)%s", response.StatusCode, data.Code, reason)
	}
	return &data.Data, nil
}

// The WBI key lookup is anonymous. Check the session used for the failed
// summary separately, at most once per ten minutes during an outage.
func (a *AISummarize) checkSummaryLogin(ctx context.Context, login *BiliLogin) string {
	if login.cookie("SESSDATA") == "" {
		return "，缺少 SESSDATA，请管理员私聊 /bili_login"
	}
	a.loginMu.Lock()
	if a.LoginInfo != login || time.Since(a.lastLoginCheck) < 10*time.Minute {
		a.loginMu.Unlock()
		return ""
	}
	a.lastLoginCheck = time.Now()
	a.loginMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := verifyBiliSession(ctx, login)
	switch {
	case err == nil:
		return "，登录状态正常"
	case errors.Is(err, errBiliLoggedOut):
		return "，账号未登录，请管理员私聊 /bili_login"
	default:
		return "，暂时无法确认登录状态"
	}
}

func (*AISummarize) timestampToString(timestamp int64) string {
	hour := timestamp / 3600
	minute := timestamp % 3600 / 60
	second := timestamp % 60
	if hour == 0 {
		return fmt.Sprintf("%02d:%02d", minute, second)
	}
	return fmt.Sprintf("%02d:%02d:%02d", hour, minute, second)
}

func (v *VideoData) Segments() []bot.Segment {
	var messageArray []bot.Segment
	if thumbnail := strings.TrimSpace(v.ThumbnailUrl); thumbnail != "" {
		messageArray = append(messageArray, bot.Image(thumbnail))
	}
	messageArray = append(messageArray, bot.Text("av"+v.Aid+"\n"))
	messageArray = append(messageArray, bot.Text(v.Title+"\n"))
	messageArray = append(messageArray, bot.Text("UP: "+v.Author+"\n"))
	if v.SubmittedAt > 0 {
		submitted := time.Unix(v.SubmittedAt, 0).In(shanghai).Format(time.DateTime)
		messageArray = append(messageArray, bot.Text("投稿时间: "+submitted+"\n"))
	}
	messageArray = append(messageArray, bot.Text("播放: "+v.Playtime+"	弹幕: "+v.Danmaku+"\n"))
	messageArray = append(messageArray, bot.Text(v.Url+"\n\n"))
	if v.Summary != "" {
		messageArray = append(messageArray, bot.Text(v.Summary))
	}
	return messageArray
}

func (l *LiveData) Segments() []bot.Segment {
	var messageArray []bot.Segment
	if l.ThumbnailUrl != "" {
		messageArray = append(messageArray, bot.Image(l.ThumbnailUrl))
	}
	messageArray = append(messageArray, bot.Text(l.Title+"\n"))
	if l.User != "" {
		messageArray = append(messageArray, bot.Text("主播: "+l.User+"\n"))
	}
	messageArray = append(messageArray, bot.Text(l.RoomId+"\n"))
	messageArray = append(messageArray, bot.Text("分区: "+l.AreaName+"\n"))
	messageArray = append(messageArray, bot.Text(l.Status+"\n"))
	messageArray = append(messageArray, bot.Text(l.Url))
	return messageArray
}

// Wbi
func signAndGenerateURL(ctx context.Context, urlStr string) (string, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return "", err
	}
	err = wbiKeys.Sign(ctx, u)
	if err != nil {
		return "", fmt.Errorf("sign error: %w", err)
	}
	return u.String(), nil
}

var wbiKeys WbiKeys

type WbiKeys struct {
	refresh        singleflight.Group
	Img            string
	Sub            string
	Mixin          string
	lastUpdateTime time.Time
}

// Sign 为链接签名
func (wk *WbiKeys) Sign(ctx context.Context, u *url.URL) (err error) {
	// Share refreshes and snapshot the result before another refresh starts.
	mixin, err, _ := wk.refresh.Do("nav", func() (any, error) {
		if err := wk.update(ctx); err != nil {
			return nil, err
		}
		return wk.Mixin, nil
	})
	if err != nil {
		return err
	}

	values := u.Query()

	values = removeUnwantedChars(values, '!', '\'', '(', ')', '*') // 必要性存疑?

	values.Set("wts", strconv.FormatInt(time.Now().Unix(), 10))

	// [url.Values.Encode] 内会对参数排序,
	// 且遍历 map 时本身就是无序的
	hash := md5.Sum([]byte(values.Encode() + mixin.(string))) // Calculate w_rid
	values.Set("w_rid", hex.EncodeToString(hash[:]))
	u.RawQuery = values.Encode()
	return nil
}

// update 按需更新
func (wk *WbiKeys) update(ctx context.Context) error {
	if time.Since(wk.lastUpdateTime) < time.Hour {
		return nil
	}

	// 测试下来不用修改 header 也能过
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.bilibili.com/x/web-interface/nav", nil)
	if err != nil {
		return err
	}
	resp, err := essentials.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			log.Printf("failed to close response body: %s", err)
		}
	}(resp.Body)
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}

	nav := Nav{}
	err = json.Unmarshal(body, &nav)
	if err != nil {
		return err
	}

	if nav.Code != 0 && nav.Code != -101 { // -101 未登录时也会返回两个 key
		return fmt.Errorf("unexpected code: %d, message: %s", nav.Code, nav.Message)
	}
	img := nav.Data.WbiImg.ImgUrl
	sub := nav.Data.WbiImg.SubUrl
	if img == "" || sub == "" {
		return fmt.Errorf("empty image or sub url: %s", body)
	}

	// https://i0.hdslb.com/bfs/wbi/7cd084941338484aae1ad9425b84077c.png
	imgParts := strings.Split(img, "/")
	subParts := strings.Split(sub, "/")

	// 7cd084941338484aae1ad9425b84077c.png
	imgPng := imgParts[len(imgParts)-1]
	subPng := subParts[len(subParts)-1]

	// 7cd084941338484aae1ad9425b84077c
	wk.Img = strings.TrimSuffix(imgPng, ".png")
	wk.Sub = strings.TrimSuffix(subPng, ".png")

	if len(wk.Img+wk.Sub) < 64 {
		return fmt.Errorf("incomplete WBI data")
	}
	wk.mixin()
	wk.lastUpdateTime = time.Now()
	return nil
}

func (wk *WbiKeys) mixin() {
	var mixin [32]byte
	wbi := wk.Img + wk.Sub
	for i := range mixin { // for i := 0; i < len(mixin); i++ {
		mixin[i] = wbi[mixinKeyEncTab[i]]
	}
	wk.Mixin = string(mixin[:])
}

var mixinKeyEncTab = [...]int{
	46, 47, 18, 2, 53, 8, 23, 32,
	15, 50, 10, 31, 58, 3, 45, 35,
	27, 43, 5, 49, 33, 9, 42, 19,
	29, 28, 14, 39, 12, 38, 41, 13,
	37, 48, 7, 16, 24, 55, 40, 61,
	26, 17, 0, 1, 60, 51, 30, 4,
	22, 25, 54, 21, 56, 59, 6, 63,
	57, 62, 11, 36, 20, 34, 44, 52,
}

func removeUnwantedChars(v url.Values, chars ...byte) url.Values {
	b := []byte(v.Encode())
	for _, c := range chars {
		b = bytes.ReplaceAll(b, []byte{c}, nil)
	}
	s, err := url.ParseQuery(string(b))
	if err != nil {
		log.Printf("Parse sanitized query: %v", err)
		return v
	}
	return s
}

type Nav struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Ttl     int    `json:"ttl"`
	Data    struct {
		WbiImg struct {
			ImgUrl string `json:"img_url"`
			SubUrl string `json:"sub_url"`
		} `json:"wbi_img"`

		// ......
	} `json:"data"`
}
