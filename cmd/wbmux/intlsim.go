package main

import (
	"context"
	"errors"
	"time"

	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/webui"
)

// runIntlSimDaily 每天自动为账号池里的每个国际版账号跑一次"模拟活跃"。
//
// 与面板上那个"模拟活跃 (+30c)"按钮完全同一条路径（webui.AutoSimulateIntlAccounts），
// 区别只是不需要人点。早上 8 点前不跑：给官方日切留时间，也避免和手动操作撞车。
// 账号池为空时用桌面端当前国际凭据回退（同样先拿预留位）；连桌面凭据也没配、
// 或账号今日都已完成，都安静跳过——这不是用户必须知道的事。
//
// 每个账号各自记录完成日期（usage.IntlSimAccountDay），所以某个账号失败不会
// 拖累其他账号，下一轮只补跑没完成的账号。
func runIntlSimDaily(ctx context.Context, srv *webui.Server) {
	ticker := time.NewTicker(20 * time.Minute)
	defer ticker.Stop()

	try := func() {
		if usage.IntlSimDisabled() {
			return
		}
		now := time.Now()
		if now.Hour() < 8 {
			return
		}
		results, err := srv.AutoSimulateIntlAccounts("")
		if err != nil {
			if errors.Is(err, webui.ErrNoIntlCred) {
				return
			}
			guiLog("国际端模拟活跃（自动）失败：%v", err)
			return
		}
		done, skipped, failed := 0, 0, 0
		for _, r := range results {
			switch {
			case r.Skipped != "":
				skipped++
			case r.OK:
				done++
			default:
				failed++
			}
		}
		if done == 0 && failed == 0 {
			return
		}
		if done > 0 {
			if failed == 0 {
				usage.MarkIntlSimDay(now.Format("2006-01-02"))
			}
			guiLog("已自动完成国际端模拟活跃：成功 %d 个，跳过（今日已完成）%d 个，失败 %d 个（官方次日发放 +30 积分）", done, skipped, failed)
			return
		}
		guiLog("国际端模拟活跃（自动）失败 %d 个账号", failed)
	}

	try()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			try()
		}
	}
}
