package dataimport

import (
	"context"
	"time"

	"github.com/HMuSeaB/wbmux/internal/variant"
)

// RunScheduler 常驻轮询到点的任务并逐个同步，直到 ctx 取消。
//
// 这是纯本地定时器：不经过大模型、不花积分，只在 wbmux 进程活着时运行
// （wbmux gui / wbmux data run）。任务本身是幂等的，重复跑不会重复进库。
func RunScheduler(ctx context.Context, probe *variant.Probe, tick time.Duration, logf func(string, ...any)) {
	if tick <= 0 {
		tick = 30 * time.Second
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	t := time.NewTicker(tick)
	defer t.Stop()

	SyncDue(ctx, probe, logf)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			SyncDue(ctx, probe, logf)
		}
	}
}

// SyncDue 立即检查并同步所有到点的启用任务，返回本次同步的任务数。
func SyncDue(ctx context.Context, probe *variant.Probe, logf func(string, ...any)) int {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	jobs, err := DueJobs(time.Now())
	if err != nil {
		logf("读取定时导入任务失败：%v", err)
		return 0
	}
	n := 0
	for _, j := range jobs {
		if ctx != nil && ctx.Err() != nil {
			return n
		}
		n++
		res, err := SyncJob(probe, j)
		if err != nil {
			logf("数据导入任务「%s」失败：%v", j.Name, err)
			continue
		}
		logf("数据导入任务「%s」完成：读取 %d 行，新增 %d，跳过 %d", j.Name, res.Seen, res.Inserted, res.Skipped)
	}
	return n
}
