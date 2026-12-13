package essentials

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"MacArthurGo/structs"
)

func TestLoginInfoRetriesAfterLateLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		send := make(chan []byte, 9)
		var info LoginInfo
		info.Start(ctx, send)
		synctest.Wait()
		if len(send) != 0 {
			t.Fatal("queried account before connection")
		}
		info.RequireUpdate()
		for _, key := range []string{"info", "friendList", "groupList"} {
			info.ReceiveEcho(&structs.EchoMessageStruct{Status: "failed", Echo: key}, send)
		}
		synctest.Wait()
		if len(send) != 3 {
			t.Fatalf("initial requests = %d", len(send))
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(send) != 6 {
			t.Fatalf("requests after retry = %d", len(send))
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(send) != 6 {
			t.Fatal("unexpected repeated retries")
		}
	})
}
