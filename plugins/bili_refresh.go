package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/antchfx/htmlquery"
)

const (
	biliPassport      = "https://passport.bilibili.com/x/passport-login/web/"
	biliUserAgent     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/135.0.0.0 Safari/537.36"
	biliCheckInterval = 24 * time.Hour
	biliRetryInterval = 15 * time.Minute
)

var errBiliLoggedOut = errors.New("Bilibili login required")

func (b *Bili) Run(send bot.Session) {
	a := b.AiSummarize
	if !a.Enabled {
		return
	}
	for send.Ctx.Err() == nil {
		delay := a.maintainLogin(send)
		select {
		case <-send.Ctx.Done():
			return
		case <-a.checkLogin:
		case <-time.After(delay):
		}
	}
}

// A summary can discover a logout before the next daily check. Never let
// concurrent video requests launch independent refreshes.
func (a *AISummarize) requestLoginCheck(login *BiliLogin) {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.LoginInfo != login || a.loginNotified || time.Since(a.lastInvalidCheck) < biliRetryInterval {
		return
	}
	select {
	case a.checkLogin <- struct{}{}:
		a.lastInvalidCheck = time.Now()
	default:
	}
}

func (a *AISummarize) maintainLogin(send bot.Session) time.Duration {
	if !a.loggingIn.CompareAndSwap(false, true) {
		return biliRetryInterval
	}
	defer a.loggingIn.Store(false)
	ctx, cancel := context.WithTimeout(send.Ctx, time.Minute)
	defer cancel()
	err := a.refreshIfNeeded(ctx)
	if err == nil {
		a.loginMu.Lock()
		a.loginNotified = false
		a.loginMu.Unlock()
		return biliCheckInterval
	}
	if !errors.Is(err, errBiliLoggedOut) {
		if send.Ctx.Err() == nil {
			log.Printf("Bili login check: %v; retrying in %s", err, biliRetryInterval)
		}
		return biliRetryInterval
	}
	a.loginMu.RLock()
	notified := a.loginNotified
	a.loginMu.RUnlock()
	if !notified && base.Config.Admin > 0 {
		_, err := send.Send(&bot.Message{Scene: bot.Friend, UserID: base.Config.Admin}, bot.Text("B 站登录信息缺失、失效或无法续期，请私聊使用 /bili_login 重新登录"))
		if err != nil {
			return biliRetryInterval
		}
		a.loginMu.Lock()
		a.loginNotified = true
		a.loginMu.Unlock()
	}
	return biliCheckInterval
}

func (login *BiliLogin) cookie(name string) string {
	if login != nil {
		for _, c := range login.Cookies {
			if c != nil && c.Name == name && c.MaxAge >= 0 {
				return c.Value
			}
		}
	}
	return ""
}

func (login *BiliLogin) addCookies(req *http.Request) {
	for _, c := range login.Cookies {
		if c != nil && c.MaxAge >= 0 {
			req.AddCookie(c)
		}
	}
}

func biliSessionClient() *http.Client {
	return &http.Client{
		Transport: essentials.HTTPClient.Transport, Timeout: essentials.HTTPClient.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Keep credentials out of URLs and logs. Callers supply fixed Bilibili endpoints.
func (login *BiliLogin) request(ctx context.Context, endpoint string, form url.Values) (*http.Response, error) {
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method = http.MethodPost
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, errors.New("invalid Bilibili endpoint")
	}
	req.Header.Set("User-Agent", biliUserAgent)
	req.Header.Set("Referer", "https://www.bilibili.com/")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://www.bilibili.com")
	}
	login.addCookies(req)
	resp, err := biliSessionClient().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("Bilibili session request failed")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("Bilibili session HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

func (login *BiliLogin) requestJSON(ctx context.Context, endpoint string, form url.Values, data any) ([]*http.Cookie, error) {
	resp, err := login.request(ctx, endpoint, form)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var result struct {
		Code *int
		Data json.RawMessage
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil || result.Code == nil {
		return nil, errors.New("invalid Bilibili session response")
	}
	switch *result.Code {
	case -101:
		return nil, errBiliLoggedOut
	case 0:
	default:
		return nil, fmt.Errorf("Bilibili session code %d", *result.Code)
	}
	if data != nil && json.Unmarshal(result.Data, data) != nil {
		return nil, errors.New("invalid Bilibili session data")
	}
	return resp.Cookies(), nil
}

func verifyBiliSession(ctx context.Context, login *BiliLogin) error {
	session := BiliLogin{Cookies: []*http.Cookie{{Name: "SESSDATA", Value: login.cookie("SESSDATA")}}}
	var nav struct {
		IsLogin bool
		Mid     int64
	}
	_, err := session.requestJSON(ctx, "https://api.bilibili.com/x/web-interface/nav", nil, &nav)
	if err != nil {
		return err
	}
	if !nav.IsLogin {
		return errors.New("unverified Bilibili session")
	}
	if id := login.cookie("DedeUserID"); id != "" && strconv.FormatInt(nav.Mid, 10) != id {
		return errors.New("unexpected Bilibili account")
	}
	return nil
}

// Only the owner of loggingIn can replace the login. The old token is kept
// until confirmation succeeds so a restart can resume without rotating twice.
func (a *AISummarize) refreshIfNeeded(ctx context.Context) error {
	a.loginMu.RLock()
	current := a.LoginInfo
	a.loginMu.RUnlock()
	if current.cookie("SESSDATA") == "" {
		return errBiliLoggedOut
	}
	var info struct {
		Refresh   *bool
		Timestamp int64
	}
	_, err := current.requestJSON(ctx, biliPassport+"cookie/info", nil, &info)
	if err != nil {
		return fmt.Errorf("cookie/info: %w", err)
	}
	if info.Refresh == nil {
		return errors.New("missing cookie refresh flag")
	}
	if current.PendingConfirm != "" {
		return a.confirmRefresh(ctx, current)
	}
	if !*info.Refresh {
		return nil
	}
	if current.RefreshToken == "" || current.cookie("bili_jct") == "" {
		return errBiliLoggedOut
	}
	if info.Timestamp <= 0 {
		return errors.New("missing Bilibili server timestamp")
	}
	csrf, err := current.refreshCSRF(ctx, info.Timestamp)
	if err != nil {
		return fmt.Errorf("refresh CSRF: %w", err)
	}
	form := url.Values{
		"csrf":          {current.cookie("bili_jct")},
		"refresh_csrf":  {csrf},
		"refresh_token": {current.RefreshToken},
		"source":        {"main_web"},
	}
	var result struct {
		Status       int
		RefreshToken string `json:"refresh_token"`
	}
	cookies, err := current.requestJSON(ctx, biliPassport+"cookie/refresh", form, &result)
	if err != nil {
		return fmt.Errorf("cookie/refresh: %w", err)
	}
	next := &BiliLogin{
		Cookies:        cookies,
		RefreshToken:   result.RefreshToken,
		TimeStamp:      info.Timestamp,
		PendingConfirm: current.RefreshToken,
	}
	session := next.cookie("SESSDATA")
	if result.Status != 0 || next.RefreshToken == "" || next.RefreshToken == current.RefreshToken ||
		next.cookie("bili_jct") == "" || session == "" || session == current.cookie("SESSDATA") {
		return errors.New("incomplete Bilibili cookie rotation")
	}
	if id := current.cookie("DedeUserID"); id != "" && next.cookie("DedeUserID") != id {
		return errors.New("Bilibili account changed during refresh")
	}
	if err := verifyBiliSession(ctx, next); err != nil {
		// Rejection of a candidate does not imply the original login expired.
		return errors.New("could not verify refreshed Bilibili session")
	}
	if err := a.storeLogin(next); err != nil {
		return fmt.Errorf("save refreshed login: %w", err)
	}
	return a.confirmRefresh(ctx, next)
}

func (a *AISummarize) confirmRefresh(ctx context.Context, current *BiliLogin) error {
	form := url.Values{"csrf": {current.cookie("bili_jct")}, "refresh_token": {current.PendingConfirm}}
	if _, err := current.requestJSON(ctx, biliPassport+"confirm/refresh", form, nil); err != nil {
		return fmt.Errorf("confirm/refresh: %w", err)
	}
	confirmed := *current
	confirmed.PendingConfirm = ""
	return a.storeLogin(&confirmed)
}

func (login *BiliLogin) refreshCSRF(ctx context.Context, timestamp int64) (string, error) {
	// Bilibili web login's public key for the correspond endpoint.
	const publicKey = "MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDLgd2OAkcGVtoE3ThUREbio0Eg" +
		"Uc/prcajMKXvkCKFCWhJYJcLkcM2DKKcSeFpD/j6Boy538YXnR6VhcuUJOhH2x71" +
		"nzPjfdTcqMz7djHum0qSZA0AyCBDABUqCrfNgCiJ00Ra7GmRj+YCK1NJEuewlb40" +
		"JNrRuoEUXpabUzGB8QIDAQAB"
	der, err := base64.StdEncoding.DecodeString(publicKey)
	if err != nil {
		return "", err
	}
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return "", err
	}
	plain := []byte("refresh_" + strconv.FormatInt(timestamp, 10))
	ciphertext, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, key.(*rsa.PublicKey), plain, nil)
	if err != nil {
		return "", err
	}
	resp, err := login.request(ctx, "https://www.bilibili.com/correspond/1/"+hex.EncodeToString(ciphertext), nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	doc, err := htmlquery.Parse(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", errors.New("invalid Bilibili refresh page")
	}
	node := htmlquery.FindOne(doc, `//div[@id="1-name"]`)
	if node != nil {
		if token := strings.TrimSpace(htmlquery.InnerText(node)); token != "" {
			return token, nil
		}
	}
	return "", errors.New("missing Bilibili refresh CSRF")
}
