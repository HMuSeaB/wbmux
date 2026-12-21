package webui

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// TestAccountLiveSingleflight 钉住同一账号的并发拉取合并成一次上游请求：
// 官方 /v3/config 对同一令牌的并发请求容易 429，额度页 + 模型页 + 同步
// 同时打开时不该各打一遍。
func TestAccountLiveSingleflight(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	var calls int32
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(120 * time.Millisecond)
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{{ID: "m1"}}}, nil
	}
	acc := credential.Account{ID: "acc_sf", UID: "uid-sf", Side: "intl", Token: "tok"}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			live, err := srv.accountLive(variant.Intl, acc, true)
			if err != nil || live == nil || !live.OK {
				t.Errorf("goroutine %d: live=%+v err=%v", i, live, err)
			}
		}(i)
	}
	wg.Wait()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("同一账号并发拉取应合并为一次上游请求，实际 %d 次", got)
	}
}

// TestAccountLiveKeepsStaleCacheOnRefreshFailure 钉住刷新失败时保留上次成功
// 缓存并说明原因，而不是把界面抹成"读取失败"。
func TestAccountLiveKeepsStaleCacheOnRefreshFailure(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	fail := false
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		if fail {
			return nil, errors.New("HTTP 429（请求过于频繁，稍后重试）")
		}
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{{ID: "m1"}}}, nil
	}
	acc := credential.Account{ID: "acc_stale", UID: "uid-stale", Side: "intl", Token: "tok"}

	if _, err := srv.accountLive(variant.Intl, acc, true); err != nil {
		t.Fatalf("首次拉取应成功: %v", err)
	}
	fail = true
	live, err := srv.accountLive(variant.Intl, acc, true)
	if err != nil {
		t.Fatalf("有旧缓存时刷新失败不应直接报错: %v", err)
	}
	if live == nil || !live.Stale || !strings.Contains(live.Err, "沿用上次缓存") {
		t.Fatalf("应返回标记为过期的旧缓存并说明原因: %+v", live)
	}
	if len(live.Models) != 1 || live.Models[0].ID != "m1" {
		t.Fatalf("旧缓存里的模型清单不应丢: %+v", live.Models)
	}
}
