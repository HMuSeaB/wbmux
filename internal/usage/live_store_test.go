package usage

import (
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/variant"
)

// TestStoreLiveAccountWritesSnapshot 守住强制刷新后的写回：主面板刷新主账号
// 额度后，embed 面板读的 LiveAccountsCached 必须立刻拿到同一份数据。
func TestStoreLiveAccountWritesSnapshot(t *testing.T) {
	// 先触发一次 Once（磁盘快照加载），再换掉全局 map，避免 Once 在断言中途
	// 把磁盘数据写进刚换好的空 map（与 TestLiveAccountsCached 同一套做法）。
	_ = LiveAccountsCached()
	liveCache.Lock()
	savedData := liveCache.data
	savedAt := liveCache.at
	liveCache.data = map[variant.ID]*LiveAccount{}
	liveCache.at = map[variant.ID]time.Time{}
	liveCache.Unlock()
	defer func() {
		liveCache.Lock()
		liveCache.data = savedData
		liveCache.at = savedAt
		liveCache.Unlock()
	}()

	StoreLiveAccount(variant.CN, &LiveAccount{
		OK:       true,
		Stale:    true,
		UID:      "uid-cn-main",
		Packages: []LivePackage{{Code: "bonus-a", Kind: "bonus", Total: 3798, Remain: 3113.44}},
	})

	got := LiveAccountsCached()
	cn := got["cn"]
	if cn == nil || !cn.OK || cn.UID != "uid-cn-main" {
		t.Fatalf("写回后应能读到国内主账号快照，得到 %+v", cn)
	}
	if cn.Stale {
		t.Error("刚写回的快照不应标记为 Stale")
	}
	if len(cn.Packages) != 1 || cn.Packages[0].Total != 3798 || cn.Packages[0].Remain != 3113.44 {
		t.Errorf("写回的积分包不对: %+v", cn.Packages)
	}

	// 失败的数据不能覆盖已有快照。
	StoreLiveAccount(variant.CN, &LiveAccount{OK: false, Err: "boom"})
	if again := LiveAccountsCached()["cn"]; again == nil || !again.OK || again.UID != "uid-cn-main" {
		t.Errorf("OK=false 的数据不应覆盖已有快照，得到 %+v", again)
	}
	if nilAcc := LiveAccountsCached()["intl"]; nilAcc != nil {
		t.Errorf("未写回的国际侧不应凭空出现: %+v", nilAcc)
	}
}
