package essentials

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"context"
	"fmt"
	"log"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type LoginInfo struct {
	mu              sync.RWMutex
	updates         chan struct{}
	groupReady      chan struct{}
	readyOnce       sync.Once
	account         bot.Account
	friends, groups []bot.Contact
	wg              sync.WaitGroup
}

var Info LoginInfo

func registerInfo() error {
	plugin := &Plugin{CommandsOnly: true,
		Name:    "info",
		Enabled: true,
		Args:    []string{"/info", "/help", "/info_update"},
		Handler: &Info,
	}
	return Register(plugin)
}

func (l *LoginInfo) Start(send bot.Session) {
	l.updates = make(chan struct{}, 1)
	l.groupReady = make(chan struct{})
	l.wg.Go(func() { l.watch(send.Ctx, send) })
}

func (l *LoginInfo) Stop() error { l.wg.Wait(); return nil }

func (l *LoginInfo) ReceiveMessage(messageStruct *bot.Message, send bot.Session) {
	switch messageStruct.Command {
	case "/info":
		friendCount, groupCount := l.Counts()
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)

		message := "MacArthurGo 运行信息\n\n"

		message += "分支: " + base.Branch + "\n" + "版本: " + base.Version + "\n" + "编译时间: " + base.BuildTime + "\n"
		message += "已运行时间: " + l.timeToString(time.Now().Unix()-base.Config.StartTime) + "\n\n"

		message += "已添加好友数量: " + strconv.Itoa(friendCount) + "\n"
		message += "已加入群组数量: " + strconv.Itoa(groupCount) + "\n\n"

		message += "已加载插件: " + strconv.Itoa(PluginCount()) + " 个\n"
		message += "Goroutine 数量: " + strconv.Itoa(runtime.NumGoroutine()) + "\n\n"

		message += "内存使用情况:\n"
		message += "Alloc = " + strconv.FormatUint(mem.Alloc/1024/1024, 10) + " MB\n"
		message += "Sys = " + strconv.FormatUint(mem.Sys/1024/1024, 10) + " MB\n"
		message += "HeapAlloc = " + strconv.FormatUint(mem.HeapAlloc/1024/1024, 10) + " MB\n"

		send.Send(messageStruct, bot.Text(message))
	case "/help":
		result := []string{"插件\t\t\t\t触发指令"}
		for _, p := range Plugins() {
			var res string
			res += p.Name
			if !p.Enabled {
				res += "(已禁用)"
			}

			res += "\t\t\t\t"
			if p.Args == nil {
				res += "无"
			} else {
				for _, arg := range p.Args {
					res += arg + "\t"
				}
			}

			result = append(result, res)
		}

		send.Send(messageStruct, bot.Text(strings.Join(result, "\n")))
	case "/info_update":
		if messageStruct.UserID != base.Config.Admin {
			send.Reply(messageStruct, bot.Text("该指令仅限管理员使用"))
			return
		}

		l.RequireUpdate()
		send.Send(messageStruct, bot.Text("信息更新请求已发送"))
	}
}

func (l *LoginInfo) refresh(send bot.Session) error {
	account, err := send.API.Login(send.Ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	notify := l.account.UIN != account.UIN
	if notify {
		l.friends, l.groups = nil, nil
	}
	l.account = account
	l.mu.Unlock()
	if notify && base.Config.Admin > 0 {
		send.Send(&bot.Message{Scene: bot.Friend, UserID: base.Config.Admin}, bot.Text("MacArthurGo 已上线"))
	}
	groups, err := send.API.Groups(send.Ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.groups = groups
	l.mu.Unlock()
	l.readyOnce.Do(func() { close(l.groupReady) })
	friends, err := send.API.Friends(send.Ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.friends = friends
	l.mu.Unlock()
	log.Printf("Account ready, %d groups and %d friends", len(groups), len(friends))
	return nil
}

func (*LoginInfo) timeToString(time int64) string {
	if time/60 == 0 {
		return fmt.Sprintf("%d秒", time)
	} else if time/3600 == 0 {
		return fmt.Sprintf("%d分%d秒", time/60, time%60)
	} else if time/86400 == 0 {
		return fmt.Sprintf("%d小时%d分%d秒", time/3600, time%3600/60, time%3600%60)
	}

	return fmt.Sprintf("%d天%d小时%d分%d秒", time/86400, time%86400/3600, time%86400%3600/60, time%86400%3600%60)
}

func (l *LoginInfo) RequireUpdate() {
	select {
	case l.updates <- struct{}{}:
	default:
	}
}

func (l *LoginInfo) watch(ctx context.Context, send bot.Session) {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		location = time.FixedZone("Asia/Shanghai", 8*60*60)
	}
	var next <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.updates:
		case <-next:
		}
		if err := l.refresh(send); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("Refresh account: %v", err)
			next = time.After(time.Minute)
		} else {
			next = time.After(untilNextMidnight(location))
		}
	}
}

func untilNextMidnight(location *time.Location) time.Duration {
	now := time.Now().In(location)
	next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, location)
	return time.Until(next)
}

func (l *LoginInfo) Counts() (friends, groups int) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.friends), len(l.groups)
}

func (l *LoginInfo) Groups() []bot.Contact {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]bot.Contact(nil), l.groups...)
}

func (l *LoginInfo) WaitForGroups(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-l.groupReady:
		return true
	}
}

func (l *LoginInfo) ForwardSender(self int64) (int64, string) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if self == 0 {
		self = l.account.UIN
	}
	if l.account.UIN == self && l.account.Nickname != "" {
		return self, l.account.Nickname
	}
	return self, "MacArthurGo"
}
