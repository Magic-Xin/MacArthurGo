package plugins

import (
	"MacArthurGo/base"
	"MacArthurGo/internal/bot"
	"MacArthurGo/plugins/essentials"
	"fmt"
	"log"
	"math/rand"
	"sort"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type DailyWaifu struct {
	loads singleflight.Group
	mu    sync.Mutex
	cache map[int64]map[int64]bot.Contact
	day   int64
	wg    sync.WaitGroup
}

func registerDailyWaifu() error {
	return essentials.Register(&essentials.Plugin{CommandsOnly: true, Name: "每日老婆", Enabled: base.Config.Plugins.Waifu.Enable, Args: base.Config.Plugins.Waifu.Args, Handler: &DailyWaifu{}})
}

func (d *DailyWaifu) Start(send bot.Session) {
	ctx := send.Ctx
	d.wg.Go(func() {
		if !essentials.Info.WaitForGroups(ctx) {
			return
		}
		for ctx.Err() == nil {
			d.refresh(send, false)
			now := time.Now().In(shanghai)
			next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, shanghai)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(next)):
			}
		}
	})
}
func (d *DailyWaifu) Stop() error { d.wg.Wait(); return nil }

var shanghai = time.FixedZone("UTC+8", 8*60*60)

func (d *DailyWaifu) refresh(send bot.Session, force bool) {
	for _, g := range essentials.Info.Groups() {
		if send.Ctx.Err() != nil {
			return
		}
		if _, err := d.pairs(send, g.GroupID, force); err != nil {
			log.Printf("Refresh daily pairs: %v", err)
		}
	}
}

// Join simultaneous loads for one group without holding the cache lock
// during Milky requests. Published pairings are immutable.
func (d *DailyWaifu) pairs(send bot.Session, group int64, force bool) (map[int64]bot.Contact, error) {
	now := time.Now().In(shanghai)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, shanghai).Unix()
	d.mu.Lock()
	if d.day < day {
		d.cache = make(map[int64]map[int64]bot.Contact)
		d.day = day
	}
	cached := d.cache[group]
	d.mu.Unlock()
	if cached != nil && !force {
		return cached, nil
	}
	value, err, _ := d.loads.Do(fmt.Sprintf("%d/%d", day, group), func() (any, error) {
		d.mu.Lock()
		cached := d.cache[group]
		d.mu.Unlock()
		if cached != nil && !force {
			return cached, nil
		}
		return d.loadPairs(send, group, day)
	})
	if err != nil {
		return nil, err
	}
	return value.(map[int64]bot.Contact), nil
}

func (d *DailyWaifu) loadPairs(send bot.Session, group, day int64) (map[int64]bot.Contact, error) {
	users, err := send.API.Members(send.Ctx, group)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, fmt.Errorf("empty member list")
	}
	users = append([]bot.Contact(nil), users...)
	sort.Slice(users, func(i, j int) bool { return users[i].UserID < users[j].UserID })
	r := rand.New(rand.NewSource(day ^ group))
	r.Shuffle(len(users), func(i, j int) { users[i], users[j] = users[j], users[i] })
	pairs := make(map[int64]bot.Contact, len(users))
	for i := 0; i+1 < len(users); i += 2 {
		a, b := users[i], users[i+1]
		pairs[a.UserID], pairs[b.UserID] = b, a
	}
	if n := len(users); n > 1 && n%2 != 0 {
		pairs[users[n-1].UserID] = users[r.Intn(n-1)]
	}
	d.mu.Lock()
	if d.day == day {
		d.cache[group] = pairs
	}
	d.mu.Unlock()
	return pairs, nil
}

func (d *DailyWaifu) ReceiveMessage(m *bot.Message, send bot.Session) {
	if !essentials.CheckArgumentArray(m.Command, base.Config.Plugins.Waifu.Args) {
		return
	}
	if m.Scene != bot.Group {
		for _, s := range m.Args {
			if s.Type == bot.TextKind && s.Text == "update" {
				if m.UserID != base.Config.Admin {
					send.Reply(m, bot.Text("该指令仅限管理员使用"))
					return
				}
				send.Reply(m, bot.Text("今日老婆信息更新中..."))
				d.refresh(send, true)
				return
			}
		}
		return
	}
	pairs, err := d.pairs(send, m.GroupID, false)
	if err != nil {
		send.Reply(m, bot.Text("获取群成员信息失败，请稍后重试"))
		return
	}
	wife, ok := pairs[m.UserID]
	if !ok {
		send.Reply(m, bot.Text("获取老婆失败, 你今天没老婆了"))
		return
	}
	name := wife.Nickname
	if wife.Card != "" {
		name = wife.Card + "(" + wife.Nickname + ")"
	}
	send.Reply(m, bot.Text(fmt.Sprintf("你今天的老婆是: %s\n%d", name, wife.UserID)), bot.Image(fmt.Sprintf("https://q1.qlogo.cn/g?b=qq&s=100&nk=%d", wife.UserID)))
}
