package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/ascii2d"
	"MacArthurGo/plugins/essentials"
	"MacArthurGo/plugins/googlelens"
	"MacArthurGo/plugins/soutubot"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type PicSearch struct {
	searches          singleflight.Group
	commands          *regexp.Regexp
	groupForward      bool
	allowPrivate      bool
	handleBannedHosts bool
	sauceNAOToken     string
	ascii2dClient     *ascii2d.Client
	soutuBotClient    *soutubot.Client
	soutuBotThreshold float64
	googleLensClient  *googlelens.Client
}

type sauceNAOResponse struct {
	Results []struct {
		Header struct {
			Similarity string `json:"similarity"`
			Thumbnail  string `json:"thumbnail"`
		} `json:"header"`
		Data struct {
			MemberName string   `json:"member_name"`
			AuthorName string   `json:"author_name"`
			Title      string   `json:"title"`
			Source     string   `json:"source"`
			ExtURLs    []string `json:"ext_urls"`
		} `json:"data"`
	} `json:"results"`
}

func registerPicSearch() error {
	cfg := base.Config.Plugins.PicSearch
	commands, err := compilePicCommands(cfg.Args)
	if err != nil {
		return fmt.Errorf("compile picSearch commands: %w", err)
	}
	asciiClient, err := ascii2d.NewClient(ascii2d.Config{
		CloudflareBypassURL: cfg.ASCII2D.CloudflareBypassURL,
		ProxyURL:            cfg.ASCII2D.ProxyURL,
		Timeout:             time.Duration(cfg.ASCII2D.TimeoutSeconds) * time.Second,
	})
	if err != nil {
		log.Printf("Ascii2d client init error: %v", err)
	}
	soutuBotBypassURL := cfg.SoutuBot.CloudflareBypassURL
	if strings.TrimSpace(soutuBotBypassURL) == "" {
		soutuBotBypassURL = cfg.ASCII2D.CloudflareBypassURL
	}
	soutuBotProxyURL := cfg.SoutuBot.ProxyURL
	if strings.TrimSpace(soutuBotProxyURL) == "" {
		soutuBotProxyURL = cfg.ASCII2D.ProxyURL
	}
	soutuBotTimeout := cfg.SoutuBot.TimeoutSeconds
	if soutuBotTimeout == 0 {
		soutuBotTimeout = cfg.ASCII2D.TimeoutSeconds
	}
	soutuBotClient, err := soutubot.NewClient(soutubot.Config{
		CloudflareBypassURL: soutuBotBypassURL,
		ProxyURL:            soutuBotProxyURL,
		Timeout:             time.Duration(soutuBotTimeout) * time.Second,
	})
	if err != nil {
		log.Printf("SoutuBot client init error: %v", err)
	}
	var googleClient *googlelens.Client
	if strings.TrimSpace(cfg.GoogleLens.APIKey) != "" {
		googleClient, err = googlelens.NewClient(googlelens.Config{
			APIKey:  cfg.GoogleLens.APIKey,
			Timeout: time.Duration(cfg.GoogleLens.TimeoutSeconds) * time.Second,
		})
		if err != nil {
			log.Printf("Google Lens client init error: %v", err)
		}
	}
	picSearch := PicSearch{
		commands:          commands,
		groupForward:      cfg.GroupForward,
		allowPrivate:      cfg.AllowPrivate,
		handleBannedHosts: cfg.HandleBannedHosts,
		sauceNAOToken:     cfg.SauceNAOToken,
		ascii2dClient:     asciiClient,
		soutuBotClient:    soutuBotClient,
		soutuBotThreshold: cfg.SoutuBot.SimilarityThreshold,
		googleLensClient:  googleClient,
	}
	plugin := &essentials.Plugin{
		Workers: 3,
		Name:    "搜图",
		Enabled: cfg.Enable,
		Args:    cfg.Args,
		Handler: &picSearch,
	}
	if err := essentials.Register(plugin); err != nil {
		return err
	}
	if !cfg.Enable {
		return nil
	}

	key := []string{"uid", "res", "created"}
	value := []string{"TEXT PRIMARY KEY NOT NULL", "TEXT NOT NULL", "NUMERIC NOT NULL"}
	err = essentials.CreateDB("picSearch", key, value)

	if err != nil {
		return fmt.Errorf("create picSearch database: %w", err)
	}
	return nil
}

func (p *PicSearch) Run(send bot.Session) {
	cfg := base.Config.Plugins.PicSearch
	essentials.DeleteExpired(send.Ctx, "picSearch", "created", cfg.ExpirationTime, cfg.IntervalTime)
}

func (p *PicSearch) ReceiveMessage(messageStruct *bot.Message, send bot.Session) {
	isGroup := messageStruct.Scene == bot.Group
	if !isGroup && !p.allowPrivate {
		return
	}
	if (isGroup || messageStruct.Command != "") && (p.commands == nil || !p.commands.MatchString(messageStruct.PlainText)) {
		return
	}
	isPurge := picPurgePattern.MatchString(messageStruct.PlainText)
	msg := messageStruct.Segments
	for _, s := range msg {
		if s.Type != bot.ReplyKind {
			continue
		}
		source, err := send.Lookup(messageStruct, s.Seq)
		if err != nil {
			send.Reply(messageStruct, bot.Text("搜图失败"))
			return
		}
		msg = source.Segments
		break
	}
	var result [][]bot.Segment
	acknowledged := false
	start := time.Now()
	for _, c := range msg {
		switch c.Type {
		case bot.ImageKind:
			imgURL := c.URI
			if strings.TrimSpace(imgURL) == "" {
				result = append(result, []bot.Segment{bot.Text("图片地址无效，无法搜图")})
				continue
			}
			if !acknowledged {
				send.Acknowledge(messageStruct)
				if send.Ctx.Err() != nil {
					return
				}
				acknowledged = true
			}

			key := "v2:" + essentials.GetImageKey(imgURL)
			cachedResult, cached := p.loadCachedResult(key)
			if cached && !isPurge {
				result = append(result, []bot.Segment{bot.Text("本次搜图结果来自数据库缓存")})
				result = append(result, cachedResult...)
				if p.soutuBotClient != nil && !hasSoutuBotResult(cachedResult) {
					soutuBotResult := p.soutuBot(send.Ctx, imgURL)
					result = append(result, soutuBotResult)
					if isCacheableSearchResult([][]bot.Segment{soutuBotResult}) {
						cachedResult = append(cachedResult, soutuBotResult)
						p.storeCachedResult(key, cachedResult, true)
					}
				}
				if p.googleLensClient != nil && !hasGoogleLensResult(cachedResult) {
					googleResult := p.googleLens(send.Ctx, imgURL)
					result = append(result, googleResult)
					if isCacheableSearchResult([][]bot.Segment{googleResult}) {
						cachedResult = append(cachedResult, googleResult)
						p.storeCachedResult(key, cachedResult, true)
					}
				}
				continue
			}

			value, _, _ := p.searches.Do(key, func() (any, error) {
				imageResult := p.searchImage(send.Ctx, imgURL)
				if isCacheableSearchResult(imageResult) {
					p.storeCachedResult(key, imageResult, cached)
				}
				return imageResult, nil
			})
			result = append(result, value.([][]bot.Segment)...)

		}
	}
	if len(result) == 0 {
		return
	}
	result = append(result, []bot.Segment{bot.Text(fmt.Sprintf("本次搜图总用时: %0.3fs", time.Since(start).Seconds()))})
	if p.groupForward {
		var data []bot.Node
		botID, botName := essentials.Info.ForwardSender(messageStruct.SelfID)
		for _, r := range result {
			data = append(data, bot.Node{UserID: botID, Name: botName, Segments: r})
		}
		send.Forward(messageStruct, data)
		return
	}

	var combined []bot.Segment
	for _, item := range result {
		combined = append(combined, item...)
	}
	send.Send(messageStruct, combined...)
}

func (p *PicSearch) searchImage(ctx context.Context, imageURL string) [][]bot.Segment {
	response := make(chan []bot.Segment, 6)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		p.sauceNAO(ctx, imageURL, response)
	}()
	go func() {
		defer wg.Done()
		p.ascii2d(ctx, imageURL, response)
	}()
	go func() {
		defer wg.Done()
		response <- p.soutuBot(ctx, imageURL)
	}()
	if p.googleLensClient != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response <- p.googleLens(ctx, imageURL)
		}()
	}
	go func() {
		wg.Wait()
		close(response)
	}()

	var result [][]bot.Segment
	for item := range response {
		result = append(result, item)
	}
	return result
}

func (p *PicSearch) loadCachedResult(key string) ([][]bot.Segment, bool) {
	rows, err := essentials.SelectDB("picSearch", "res", "uid", key)
	if err != nil {
		log.Printf("Select picSearch cache error: %v", err)
		return nil, false
	}
	if len(rows) == 0 {
		return nil, false
	}
	encoded, ok := rows[0]["res"].(string)
	if !ok || encoded == "" {
		return nil, false
	}
	var result [][]bot.Segment
	if err = json.Unmarshal([]byte(encoded), &result); err != nil {
		log.Printf("Unmarshal cached message error: %v", err)
		return nil, false
	}
	result = removeLegacyGoogleSearchResults(result)
	result = removeLegacySoutuBotResults(result)
	if !isCacheableSearchResult(result) {
		return nil, false
	}
	return result, true
}

func removeLegacyGoogleSearchResults(results [][]bot.Segment) [][]bot.Segment {
	filtered := results[:0]
	for _, item := range results {
		legacy := false
		for _, segment := range item {
			if segment.Type != "text" {
				continue
			}
			text := segment.Text
			if strings.HasPrefix(text, "Google 搜图") {
				legacy = true
				break
			}
		}
		if !legacy {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func removeLegacySoutuBotResults(results [][]bot.Segment) [][]bot.Segment {
	filtered := results[:0]
	for _, item := range results {
		legacy := false
		for _, segment := range item {
			if segment.Type != "text" {
				continue
			}
			text := segment.Text
			if isLegacySoutuBotResult(text) {
				legacy = true
				break
			}
		}
		if !legacy {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func isLegacySoutuBotResult(text string) bool {
	if strings.HasPrefix(text, "SoutuBot\n") {
		return !soutubot.IsFormattedMatches(text)
	}
	englishLabels := strings.Contains(text, " | Similarity: ") &&
		strings.Contains(text, " | Language: ") &&
		strings.Contains(text, " | Source: ")
	chineseLabels := strings.Contains(text, " | 相似度: ") &&
		strings.Contains(text, " | 语言: ") &&
		strings.Contains(text, " | 来源: ")
	missingOnly := text == "未找到日文结果\n未找到中文结果" ||
		text == "未找到日文结果\n未找到中文结果\n未找到英文结果"
	return englishLabels || chineseLabels || missingOnly
}

func (p *PicSearch) storeCachedResult(key string, result [][]bot.Segment, exists bool) {
	encoded, err := json.Marshal(result)
	if err != nil {
		log.Printf("Marshal search result error: %v", err)
		return
	}
	now := time.Now().Unix()
	if exists {
		err = essentials.UpdateDB("picSearch", "uid", key, []string{"res", "created"}, []any{string(encoded), now})
	} else {
		err = essentials.InsertDB("picSearch", []string{"uid", "res", "created"}, []any{key, string(encoded), now})
		if err != nil {
			err = essentials.UpdateDB("picSearch", "uid", key, []string{"res", "created"}, []any{string(encoded), now})
		}
	}
	if err != nil {
		log.Printf("Store picSearch cache error: %v", err)
	}
}

func isCacheableSearchResult(result [][]bot.Segment) bool {
	if len(result) == 0 {
		return false
	}
	for _, item := range result {
		for _, segment := range item {
			if segment.Type != "text" {
				continue
			}
			text := segment.Text
			if strings.HasPrefix(text, "ascii2d：") || strings.HasPrefix(text, "SauceNAO：") || strings.HasPrefix(text, "SoutuBot：") || strings.HasPrefix(text, "Google Lens：") {
				return false
			}
		}
	}
	return true
}

func (p *PicSearch) sauceNAO(ctx context.Context, imageURL string, response chan<- []bot.Segment) {
	const api = "https://saucenao.com/search.php"
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	imgData, err := essentials.FetchImageData(ctx, imageURL)
	if err != nil {
		log.Printf("SauceNAO image fetch error: %v", err)
		response <- []bot.Segment{bot.Text("SauceNAO：下载待搜索图片失败")}
		return
	}

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", "image.jpg")
	if err != nil {
		log.Printf("SauceNAO create file field error: %v", err)
		response <- []bot.Segment{bot.Text("SauceNAO：创建请求失败")}
		return
	}
	if _, err = io.Copy(part, imgData); err != nil {
		log.Printf("SauceNAO write image data error: %v", err)
		response <- []bot.Segment{bot.Text("SauceNAO：创建请求失败")}
		return
	}
	fields := map[string]string{
		"db":          "999",
		"output_type": "2",
		"testmode":    "1",
		"numres":      "1",
		"api_key":     p.sauceNAOToken,
	}
	for name, value := range fields {
		if err = writer.WriteField(name, value); err != nil {
			log.Printf("SauceNAO write field error: %v", err)
			response <- []bot.Segment{bot.Text("SauceNAO：创建请求失败")}
			return
		}
	}
	if err = writer.Close(); err != nil {
		log.Printf("SauceNAO close multipart error: %v", err)
		response <- []bot.Segment{bot.Text("SauceNAO：创建请求失败")}
		return
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api, body)
	if err != nil {
		log.Printf("SauceNAO request error: %v", err)
		response <- []bot.Segment{bot.Text("SauceNAO：创建请求失败")}
		return
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	client := &http.Client{Timeout: 45 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("SauceNAO response error: %v", err)
		response <- []bot.Segment{bot.Text("SauceNAO：请求失败")}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("SauceNAO returned %s", resp.Status)
		response <- []bot.Segment{bot.Text(fmt.Sprintf("SauceNAO：服务返回 %s", resp.Status))}
		return
	}

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		log.Printf("SauceNAO read response error: %v", err)
		response <- []bot.Segment{bot.Text("SauceNAO：读取响应失败")}
		return
	}
	var payload sauceNAOResponse
	if err = json.Unmarshal(respBody, &payload); err != nil {
		log.Printf("SauceNAO decode response error: %v", err)
		response <- []bot.Segment{bot.Text("SauceNAO：解析响应失败")}
		return
	}
	if len(payload.Results) == 0 {
		response <- []bot.Segment{bot.Text("SauceNAO：未找到相似图片")}
		return
	}
	result := payload.Results[0]
	similarity, _ := strconv.ParseFloat(result.Header.Similarity, 64)
	author := result.Data.MemberName
	if author == "" {
		author = result.Data.AuthorName
	}
	sourceURL := result.Data.Source
	var extURL string
	if len(result.Data.ExtURLs) > 0 {
		extURL = result.Data.ExtURLs[0]
	}

	r := []bot.Segment{bot.Text("SauceNAO\n")}
	if imageBase64 := p.ThumbnailToBase64(ctx, result.Header.Thumbnail); imageBase64 != nil {
		r = append(r, bot.Image(*imageBase64))
	}

	msg := fmt.Sprintf("\n相似度: %.2f%%\n", similarity)
	if result.Data.Title != "" {
		msg += "「" + result.Data.Title + "」"
		if author != "" {
			msg += "/「" + author + "」"
		}
		msg += "\n"
	}
	if sourceURL != "" {
		if p.handleBannedHosts {
			p.HandleBannedHostsArray(&sourceURL)
		}
		msg += sourceURL + "\n"
	}
	if extURL != "" {
		if p.handleBannedHosts {
			p.HandleBannedHostsArray(&extURL)
		}
		msg += extURL
	}
	r = append(r, bot.Text(msg))
	response <- r
}

func (p *PicSearch) ascii2d(ctx context.Context, imageURL string, response chan<- []bot.Segment) {
	if p.ascii2dClient == nil {
		response <- []bot.Segment{bot.Text("ascii2d：客户端配置无效，请检查绕过服务地址")}
		return
	}

	results, err := p.ascii2dClient.Search(ctx, imageURL)
	if err != nil {
		log.Printf("Ascii2d search warning: %v", err)
	}
	if len(results) == 0 {
		message := "ascii2d：搜索失败，详细原因请查看程序日志"
		if err != nil {
			switch {
			case strings.Contains(err.Error(), "CloudflareBypassForScraping"):
				message = "ascii2d：CloudflareBypassForScraping 请求失败，请检查服务、网络或代理"
			case strings.Contains(err.Error(), "could not recover the ascii2d result URL"):
				message = "ascii2d：无法识别搜索结果页，请查看程序日志"
			}
		}
		response <- []bot.Segment{bot.Text(message)}
		return
	}

	modeLabels := map[string]string{"color": "色合搜索", "bovw": "特征搜索"}
	for _, result := range results {
		label := modeLabels[result.Mode]
		if label == "" {
			label = result.Mode
		}
		message := []bot.Segment{bot.Text(fmt.Sprintf("ascii2d %s\n", label))}
		if thumbnail, downloadErr := p.ascii2dClient.DownloadThumbnail(ctx, result); downloadErr == nil {
			encoded := "base64://" + base64.StdEncoding.EncodeToString(thumbnail)
			message = append(message, bot.Image(encoded))
		} else if result.Thumbnail != "" {
			log.Printf("Ascii2d thumbnail download error: %v", downloadErr)
		}

		link := result.URL
		authorURL := result.AuthorURL
		if p.handleBannedHosts {
			p.HandleBannedHostsArray(&link)
			p.HandleBannedHostsArray(&authorURL)
		}
		var details []string
		if result.Info != "" || result.SourceType != "" {
			details = append(details, strings.TrimSpace(result.Info+" "+result.SourceType))
		}
		title := "「" + result.Title + "」"
		if result.Author != "" {
			title += "/「" + result.Author + "」"
		}
		details = append(details, title, link)
		if authorURL != "" {
			details = append(details, "作者: "+authorURL)
		}
		message = append(message, bot.Text("\n"+strings.Join(details, "\n")))
		response <- message
	}
}

func (p *PicSearch) soutuBot(ctx context.Context, imageURL string) []bot.Segment {
	if p.soutuBotClient == nil {
		return []bot.Segment{bot.Text("SoutuBot：客户端配置无效，请检查 CloudflareBypassForScraping 地址")}
	}

	imageData, err := essentials.FetchImageData(ctx, imageURL)
	if err != nil {
		log.Printf("SoutuBot image fetch error: %v", err)
		return []bot.Segment{bot.Text("SoutuBot：下载待搜索图片失败")}
	}
	result, err := p.soutuBotClient.Search(ctx, imageData.Bytes())
	if err != nil {
		log.Printf("SoutuBot search error: %v", err)
		message := "SoutuBot：搜索失败，详细原因请查看程序日志"
		if strings.Contains(err.Error(), "CloudflareBypassForScraping") {
			message = "SoutuBot：CloudflareBypassForScraping 请求失败，请检查服务、网络或代理"
		}
		return []bot.Segment{bot.Text(message)}
	}
	if len(result.Data) == 0 {
		return []bot.Segment{bot.Text("SoutuBot：未找到相似结果")}
	}

	matches, maxSimilarity := soutubot.SelectBestMatches(result.Data, p.soutuBotThreshold)
	if maxSimilarity < p.soutuBotThreshold {
		return []bot.Segment{bot.Text(fmt.Sprintf("SoutuBot：置信度过低（最高 Similarity %.2f%%，阈值 %.2f%%）", maxSimilarity, p.soutuBotThreshold))}
	}
	return []bot.Segment{bot.Text(soutubot.FormatMatches(matches))}
}

func (p *PicSearch) googleLens(ctx context.Context, imageURL string) []bot.Segment {
	result, err := p.googleLensClient.Search(ctx, imageURL)
	if err != nil {
		log.Printf("Google Lens search error: %v", err)
		return []bot.Segment{bot.Text("Google Lens：搜索失败，详细原因请查看程序日志")}
	}

	message := []bot.Segment{bot.Text("Google Lens\n")}
	if thumbnail := p.ThumbnailToBase64(ctx, result.Thumbnail); thumbnail != nil {
		message = append(message, bot.Image(*thumbnail))
	} else {
		message = append(message, bot.Image(result.Thumbnail))
	}
	link := result.Link
	if p.handleBannedHosts {
		p.HandleBannedHostsArray(&link)
	}
	var details []string
	if result.Title != "" {
		details = append(details, "「"+result.Title+"」")
	}
	details = append(details, link)
	message = append(message, bot.Text("\n"+strings.Join(details, "\n")))
	return message
}

func hasSoutuBotResult(results [][]bot.Segment) bool {
	for _, item := range results {
		for _, segment := range item {
			if segment.Type != "text" {
				continue
			}
			text := segment.Text
			if soutubot.IsFormattedMatches(text) {
				return true
			}
		}
	}
	return false
}

func hasGoogleLensResult(results [][]bot.Segment) bool {
	for _, item := range results {
		for _, segment := range item {
			if segment.Type != "text" {
				continue
			}
			text := segment.Text
			if strings.HasPrefix(text, "Google Lens\n") {
				return true
			}
		}
	}
	return false
}

var picPurgePattern = regexp.MustCompile(`purge(?:$|\W)`)

func compilePicCommands(args []string) (*regexp.Regexp, error) {
	var patterns []string
	for _, arg := range args {
		if arg != "" {
			patterns = append(patterns, regexp.QuoteMeta(arg))
		}
	}
	if len(patterns) == 0 {
		return nil, nil
	}
	return regexp.Compile(`(?:` + strings.Join(patterns, "|") + `)(?:$|\W)`)
}

func (p *PicSearch) HandleBannedHostsArray(str *string) {
	bannedHosts := []string{"danbooru.donmai.us", "konachan.com"}
	*str = strings.Replace(*str, "//", "//\u200B", -1)
	for _, host := range bannedHosts {
		*str = strings.Replace(*str, host, strings.Replace(host, ".", ".\u200B", -1), -1)
	}
}

func (p *PicSearch) ThumbnailToBase64(ctx context.Context, url string) *string {
	if strings.TrimSpace(url) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		log.Printf("Thumbnail request error: %v", err)
		return nil
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/135.0.0.0 Safari/537.36")

	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("Thumbnail response error: %v", err)
		return nil
	}

	defer func() {
		err := resp.Body.Close()
		if err != nil {
			log.Printf("Thumbnail response close error: %v", err)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		log.Printf("Thumbnail response status: %s", resp.Status)
		return nil
	}

	imageData, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20+1))
	if err != nil {
		log.Printf("Thumbnail read error: %v", err)
		return nil
	}
	if len(imageData) > 10<<20 {
		log.Printf("Thumbnail exceeds 10 MiB")
		return nil
	}

	imageBase64 := "base64://" + base64.StdEncoding.EncodeToString(imageData)
	return &imageBase64
}
