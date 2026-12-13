package essentials

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"MacArthurGo/internal/bot"
)

type loginAPI struct {
	bot.API
	calls atomic.Int32
}

func (a *loginAPI) Login(context.Context) (bot.Account, error) {
	if a.calls.Add(1) == 1 {
		return bot.Account{}, errors.New("not logged in")
	}
	return bot.Account{UIN: 9, Nickname: "ready"}, nil
}
func (*loginAPI) Groups(context.Context) ([]bot.Contact, error) {
	return []bot.Contact{{GroupID: 42}}, nil
}
func (*loginAPI) Friends(context.Context) ([]bot.Contact, error) { return []bot.Contact{}, nil }

func TestLoginInfoRetriesAfterLateLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		api := &loginAPI{}
		var info LoginInfo
		info.Start(bot.Session{Ctx: ctx, API: api})
		synctest.Wait()
		if api.calls.Load() != 0 {
			t.Fatal("queried before connection")
		}
		info.RequireUpdate()
		synctest.Wait()
		if api.calls.Load() != 1 {
			t.Fatal("missing login request")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if api.calls.Load() != 2 || !info.WaitForGroups(ctx) || info.Groups()[0].GroupID != 42 {
			t.Fatal("missing retry or group list")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if api.calls.Load() != 2 {
			t.Fatal("repeated retries")
		}
		info.RequireUpdate()
		synctest.Wait()
		if api.calls.Load() != 3 {
			t.Fatal("reconnect did not refresh")
		}
		cancel()
		info.Stop()
	})
}
