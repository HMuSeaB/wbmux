package main

import (
	"strings"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/embedstats"
	"github.com/HMuSeaB/wbmux/internal/gatewayaudit"
	"github.com/HMuSeaB/wbmux/internal/sessiontelemetry"
	"github.com/HMuSeaB/wbmux/internal/webui"
)

func TestCompactTokens(t *testing.T) {
	cases := []struct {
		n    int
		want string
	}{
		{500, "500"},
		{1500, "1.5k"},
		{10000, "10k"},
		{408295, "408k"},
		{1200000, "1.20M"},
	}
	for _, c := range cases {
		if got := compactTokens(c.n); got != c.want {
			t.Errorf("compactTokens(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestEmbedStatsTextEmpty(t *testing.T) {
	// 默认没有请求时，返回暂无请求或基于本地会话
	text, _ := embedStatsText(nil, nil, nil, nil)
	if text == "" {
		t.Error("embedStatsText 不应返回空字符串")
	}
}

func TestGenRate(t *testing.T) {
	// 少量 token 忽略
	if r := genRate(10, 1000, 100); r != 0 {
		t.Errorf("token < 20 时应返回 0，得到 %f", r)
	}
	// 正常流速计算
	r := genRate(100, 1000, 500) // genMs = 500ms, 100 tokens -> 200 tok/s
	if r != 200 {
		t.Errorf("genRate 期望 200，得到 %f", r)
	}
}

func TestEmbedStatsTextGatewayPriority(t *testing.T) {
	// 往网关记录塞一条最近数据
	now := time.Now()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash",
		PromptTokens:     260000,
		CompletionTokens: 50,
		TotalTokens:      260050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        now,
	})

	text, level := embedStatsText(nil, nil, nil, nil)
	if !strings.Contains(text, "260k") {
		t.Errorf("期望包含 260k，得到 %q", text)
	}
	if level != "warn" {
		t.Errorf("260k 应为 warn 等级，得到 %q", level)
	}
}

func TestQuotaCapsuleText(t *testing.T) {
	// rate_limited：短模型名 + 恢复时刻，level=warn
	text, level, ok := quotaCapsuleText("hy4-preview-f", &webui.ProxyQuota{
		Model:     "hy4-preview-f",
		State:     "rate_limited",
		UntilText: "2026-09-29 22:18:43 UTC+8",
	})
	if !ok || text != "hy4-preview-f 限流 22:18 恢复" || level != "warn" {
		t.Errorf("限流文案应为 hy4-preview-f 限流 22:18 恢复/warn，得到 %q/%q/ok=%v", text, level, ok)
	}

	// 没给恢复时刻也不编时间
	text, level, ok = quotaCapsuleText("hy4-preview-f", &webui.ProxyQuota{
		Model: "hy4-preview-f",
		State: "rate_limited",
	})
	if !ok || text != "hy4-preview-f 限流" || level != "warn" {
		t.Errorf("无恢复时刻应为 hy4-preview-f 限流/warn，得到 %q/%q/ok=%v", text, level, ok)
	}

	// exhausted：固定文案，level=bad
	text, level, ok = quotaCapsuleText("deepseek-v4.1-flash", &webui.ProxyQuota{
		Model: "deepseek-v4.1-flash",
		State: "exhausted",
	})
	if !ok || text != "额度用尽" || level != "bad" {
		t.Errorf("用尽文案应为 额度用尽/bad，得到 %q/%q/ok=%v", text, level, ok)
	}

	// upstream_error 与 nil 都不改写
	if _, _, ok := quotaCapsuleText("m", &webui.ProxyQuota{State: "upstream_error"}); ok {
		t.Error("上游故障不应改写胶囊")
	}
	if _, _, ok := quotaCapsuleText("m", nil); ok {
		t.Error("nil 不应改写胶囊")
	}
}

func TestQuotaResetHM(t *testing.T) {
	// UntilMs 优先：按本地时区取 HH:MM
	ms := time.Date(2026, 9, 29, 22, 18, 43, 0, time.Local).UnixMilli()
	if got := quotaResetHM(&webui.ProxyQuota{UntilMs: ms}); got != "22:18" {
		t.Errorf("UntilMs 应解析为 22:18，得到 %q", got)
	}
	// 没有 UntilMs 时从 UntilText 原文里抓
	if got := quotaResetHM(&webui.ProxyQuota{UntilText: "2026-09-29 22:18:43 UTC+8"}); got != "22:18" {
		t.Errorf("UntilText 应解析为 22:18，得到 %q", got)
	}
	if got := quotaResetHM(&webui.ProxyQuota{}); got != "" {
		t.Errorf("都没有时应返回空，得到 %q", got)
	}
	if got := quotaResetHM(nil); got != "" {
		t.Errorf("nil 应返回空，得到 %q", got)
	}
}

func TestEmbedStatsTextQuotaLimited(t *testing.T) {
	now := time.Now()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "hy4-preview-f",
		PromptTokens:     260000,
		CompletionTokens: 50,
		TotalTokens:      260050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        now,
	})
	lookup := func(model string) *webui.ProxyQuota {
		if model == "hy4-preview-f" {
			return &webui.ProxyQuota{
				Model:     "hy4-preview-f",
				State:     "rate_limited",
				UntilText: "2026-09-29 22:18:43 UTC+8",
			}
		}
		return nil
	}
	text, level := embedStatsText(nil, lookup, nil, nil)
	if text != "hy4-preview-f 限流 22:18 恢复" || level != "warn" {
		t.Errorf("限流时胶囊应改写，得到 %q/%q", text, level)
	}
}

func TestEmbedStatsTextQuotaExhausted(t *testing.T) {
	now := time.Now()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash",
		PromptTokens:     100000,
		CompletionTokens: 50,
		TotalTokens:      100050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        now,
	})
	lookup := func(model string) *webui.ProxyQuota {
		if model == "deepseek-v4.1-flash" {
			return &webui.ProxyQuota{Model: "deepseek-v4.1-flash", State: "exhausted"}
		}
		return nil
	}
	text, level := embedStatsText(nil, lookup, nil, nil)
	if text != "额度用尽" || level != "bad" {
		t.Errorf("用尽时胶囊应为 额度用尽/bad，得到 %q/%q", text, level)
	}
}

func TestEmbedStatsTextQuotaLookupMiss(t *testing.T) {
	// 查不到限流（lookup 返回 nil）时胶囊一个字不改
	now := time.Now()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash",
		PromptTokens:     260000,
		CompletionTokens: 50,
		TotalTokens:      260050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        now,
	})
	text, level := embedStatsText(nil, func(string) *webui.ProxyQuota { return nil }, nil, nil)
	if !strings.Contains(text, "260k") || level != "warn" {
		t.Errorf("无额度数据时应保持原样，得到 %q/%q", text, level)
	}
}

func TestEmbedStatsTextFromHold(t *testing.T) {
	// 遥测一时找不到记录（新一轮生成中旧记录被挤出窗口）时，胶囊拿上一次
	// 新鲜的 last 显示，而不是"暂无请求"/"空闲"。
	now := time.Now()
	hold := embedstats.NewLastHold[lastSample]()
	hold.Serve(&lastSample{promptTokens: 61000, timestamp: now, midPart: "Kimi-K3.1-Pro", model: "Kimi-K3.1-Pro"}, now)

	text, level := embedStatsTextFrom(gatewayaudit.Summary{}, nil, nil, nil, hold)
	// 胶囊只显示上下文；模型名、速率、今日都在面板里。
	if text != "61k" || level != "" {
		t.Errorf("兜底时应显示上一次的 61k，得到 %q/%q", text, level)
	}
}

func TestEmbedStatsTextFromHoldEmpty(t *testing.T) {
	// 两边都没有 → 暂无请求
	text, _ := embedStatsTextFrom(gatewayaudit.Summary{}, nil, nil, nil, embedstats.NewLastHold[lastSample]())
	if text != "暂无请求" {
		t.Errorf("无数据时应为 暂无请求，得到 %q", text)
	}
}

func TestEmbedStatsTextFromHoldReplace(t *testing.T) {
	// 更新的记录一到就替换兜底
	now := time.Now()
	hold := embedstats.NewLastHold[lastSample]()
	hold.Serve(&lastSample{promptTokens: 48000, timestamp: now.Add(-10 * time.Minute), midPart: "Kimi-K3.1-Pro", model: "Kimi-K3.1-Pro"}, now.Add(-10*time.Minute))

	sum := gatewayaudit.Summary{RecentRecords: []gatewayaudit.Record{{
		ModelRequested:   "deepseek-v4.1-flash",
		PromptTokens:     61000,
		CompletionTokens: 50,
		TotalTokens:      61050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        now,
	}}}
	text, _ := embedStatsTextFrom(sum, nil, nil, nil, hold)
	if !strings.Contains(text, "61k") {
		t.Errorf("新记录应替换兜底，得到 %q", text)
	}
}

func TestEmbedStatsTextFromHoldAged(t *testing.T) {
	// 兜底 40 分钟后：显示旧值 + 多久前，不着色
	now := time.Now()
	hold := embedstats.NewLastHold[lastSample]()
	hold.Serve(&lastSample{promptTokens: 61000, timestamp: now.Add(-40 * time.Minute), midPart: "Kimi-K3.1-Pro", model: "Kimi-K3.1-Pro"}, now.Add(-40*time.Minute))

	text, level := embedStatsTextFrom(gatewayaudit.Summary{}, nil, nil, nil, hold)
	if text != "61k · 40m 前" || level != "" {
		t.Errorf("40 分钟前的兜底应显示 61k · 40m 前且不着色，得到 %q/%q", text, level)
	}
}
func seedCapsuleRecord(t *testing.T) {
	t.Helper()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash",
		PromptTokens:     100000,
		CompletionTokens: 50,
		TotalTokens:      100050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        time.Now(),
	})
}

// TestCapsuleQuotaText 钉住常驻段的拼法：两边都有压成一段，
// 只有一边只显示那一边，没数据返回 ""，未知档位跳过不编。
func TestCapsuleQuotaText(t *testing.T) {
	cases := []struct {
		in   []webui.CapsulePackage
		want string
	}{
		{nil, ""},
		{[]webui.CapsulePackage{}, ""},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 62}}, "国62%"},
		{[]webui.CapsulePackage{{Side: "intl", Percent: 41}}, "际41%"},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 62}, {Side: "intl", Percent: 41}}, "国62%·际41%"},
		{[]webui.CapsulePackage{{Side: "xx", Percent: 50}}, ""},
	}
	for _, c := range cases {
		if got := capsuleQuotaText(c.in); got != c.want {
			t.Errorf("capsuleQuotaText(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestEmbedStatsTextCapsuleQuotaBoth 两边有数据时胶囊末尾多一段
// "国62%·际41%"，且是最后一段。
func TestEmbedStatsTextCapsuleQuotaBoth(t *testing.T) {
	seedCapsuleRecord(t)
	pkgs := func() []webui.CapsulePackage {
		return []webui.CapsulePackage{{Side: "cn", Percent: 62}, {Side: "intl", Percent: 41}}
	}
	text, _ := embedStatsText(nil, nil, pkgs, nil)
	if !strings.Contains(text, "100k") {
		t.Errorf("基础文案应含 100k，得到 %q", text)
	}
	if !strings.HasSuffix(text, "国62%·际41%") {
		t.Errorf("两边有数据时胶囊末尾应为 国62%%·际41%%，得到 %q", text)
	}
}

// TestEmbedStatsTextCapsuleQuotaOneSide 只有一边有数据时只显示那一边。
func TestEmbedStatsTextCapsuleQuotaOneSide(t *testing.T) {
	seedCapsuleRecord(t)
	text, _ := embedStatsText(nil, nil, func() []webui.CapsulePackage {
		return []webui.CapsulePackage{{Side: "cn", Percent: 62}}
	}, nil)
	if !strings.Contains(text, "国62%") || strings.Contains(text, "际") {
		t.Errorf("只有国内档时应只显示 国62%%，得到 %q", text)
	}
}

// TestEmbedStatsTextCapsuleQuotaNoData 没数据时文案与原来一模一样：
// 同一份账本状态下，回调返回空与回调为 nil 的两次调用输出完全相同，
// 且都不含额度段。
func TestEmbedStatsTextCapsuleQuotaNoData(t *testing.T) {
	seedCapsuleRecord(t)
	a, levelA := embedStatsText(nil, nil, nil, nil)
	b, levelB := embedStatsText(nil, nil, func() []webui.CapsulePackage { return nil }, nil)
	if a != b || levelA != levelB {
		t.Errorf("没数据时两次调用应完全相同，得到 %q/%q 与 %q/%q", a, levelA, b, levelB)
	}
	if strings.Contains(a, "国") || strings.Contains(a, "际") {
		t.Errorf("没数据时不应出现额度段，得到 %q", a)
	}
}

// TestEmbedStatsTextCapsuleQuotaLimited 限流改写仍优先：常驻段不出现。
func TestEmbedStatsTextCapsuleQuotaLimited(t *testing.T) {
	now := time.Now()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "hy4-preview-f",
		PromptTokens:     260000,
		CompletionTokens: 50,
		TotalTokens:      260050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        now,
	})
	lookup := func(model string) *webui.ProxyQuota {
		if model == "hy4-preview-f" {
			return &webui.ProxyQuota{
				Model:     "hy4-preview-f",
				State:     "rate_limited",
				UntilText: "2026-09-29 22:18:43 UTC+8",
			}
		}
		return nil
	}
	pkgs := func() []webui.CapsulePackage {
		return []webui.CapsulePackage{{Side: "cn", Percent: 62}, {Side: "intl", Percent: 41}}
	}
	text, level := embedStatsText(nil, lookup, pkgs, nil)
	if text != "hy4-preview-f 限流 22:18 恢复" || level != "warn" {
		t.Errorf("限流时胶囊应改写且不带常驻段，得到 %q/%q", text, level)
	}
}

// TestEmbedStatsTextCapsuleQuotaExhausted 用尽改写仍优先：常驻段不出现。
func TestEmbedStatsTextCapsuleQuotaExhausted(t *testing.T) {
	now := time.Now()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash",
		PromptTokens:     100000,
		CompletionTokens: 50,
		TotalTokens:      100050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        now,
	})
	lookup := func(model string) *webui.ProxyQuota {
		if model == "deepseek-v4.1-flash" {
			return &webui.ProxyQuota{Model: "deepseek-v4.1-flash", State: "exhausted"}
		}
		return nil
	}
	pkgs := func() []webui.CapsulePackage {
		return []webui.CapsulePackage{{Side: "cn", Percent: 62}}
	}
	text, level := embedStatsText(nil, lookup, pkgs, nil)
	if text != "额度用尽" || level != "bad" {
		t.Errorf("用尽时胶囊应为 额度用尽/bad 且不带常驻段，得到 %q/%q", text, level)
	}
}

// TestObserveLocalUsageDedups 验证直连记录落账本时按
// sessionId+timestamp+totalTokens 去重：daemon 每 3 秒巡检会重复看到同一条。
func TestObserveLocalUsageDedups(t *testing.T) {
	gatewayaudit.Default().Clear()
	now := time.Now()
	m := &sessiontelemetry.SessionMetric{
		SessionID: "sess-test-1", Model: "Kimi-K3.1-Pro", Side: "cn",
		Timestamp: now, PromptTokens: 49000, CompletionTokens: 200, TotalTokens: 49200,
	}
	observeLocalUsage(m)
	observeLocalUsage(m)

	var locals []gatewayaudit.Record
	for _, r := range gatewayaudit.Default().GetSummary(5).RecentRecords {
		if r.Source == "local" {
			locals = append(locals, r)
		}
	}
	if len(locals) != 1 {
		t.Fatalf("重复巡检应只落 1 条 local 记录，得到 %d", len(locals))
	}
	if locals[0].ModelRequested != "Kimi-K3.1-Pro" || locals[0].SessionID != "sess-test-1" {
		t.Errorf("记录字段不对: %+v", locals[0])
	}
	if locals[0].TTFTMs != 0 || locals[0].IsStream {
		t.Errorf("直连记录不应编造 TTFT 或流式标记: %+v", locals[0])
	}
}

// TestEmbedStatsTextFromLedger 验证网关与直连记录落在同一张账本后：
// last 取两者中更新的那条、今日按账本累加（不再另行叠加）。
func TestEmbedStatsTextFromLedger(t *testing.T) {
	gatewayaudit.Default().Clear()
	now := time.Now()
	gatewayaudit.Default().ObserveLocalSession(gatewayaudit.LocalSessionUsage{
		SessionID: "s1", Model: "Kimi-K3.1-Pro", Side: "cn",
		Timestamp:    now.Add(-2 * time.Minute),
		PromptTokens: 49000, CompletionTokens: 200, TotalTokens: 49200,
	})
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested: "deepseek-v4.1-flash",
		PromptTokens:   150000, CompletionTokens: 500, TotalTokens: 150500,
		StatusCode: 200, IsStream: true,
		Timestamp: now.Add(-time.Minute), DurationMs: 2000, TTFTMs: 500,
	})

	text, _ := embedStatsText(nil, nil, nil, nil)
	if !strings.Contains(text, "150k") {
		t.Errorf("last 应取更新的网关记录 150k，得到 %q", text)
	}
	// 今日用量不再上胶囊（面板里有），这里只钉住 last 取自更新的一条。
	if strings.Contains(text, "今日") {
		t.Errorf("胶囊不应再显示今日用量，得到 %q", text)
	}
}

// TestCapsuleQuotaTextExpiring 验证一周内清零且还有余额时，胶囊额度段
// 后面贴天数（`国62%·3d`）；已经 0% 的档位不贴，避免与限流文案重复。
func TestCapsuleQuotaTextExpiring(t *testing.T) {
	got := capsuleQuotaText([]webui.CapsulePackage{
		{Side: "cn", Percent: 62, DaysLeft: 3, Expiring: true},
		{Side: "intl", Percent: 41, DaysLeft: 20},
	})
	if got != "国62%·3d·际41%" {
		t.Errorf("应只给快到期的国内档贴天数，得到 %q", got)
	}
	if got := capsuleQuotaText([]webui.CapsulePackage{
		{Side: "intl", Percent: 0, DaysLeft: 3, Expiring: true},
	}); got != "际0%" {
		t.Errorf("0%% 时不应贴天数，得到 %q", got)
	}
}

// TestQuotaLevel 钉住胶囊额度告警口径：与面板共用
// internal/embedstats.QuotaLevel（<20% 黄、<10% 红；2026-11-22 起
// 从 <5% 才红统一过来）。用尽（0%）的档不参与。
func TestQuotaLevel(t *testing.T) {
	cases := []struct {
		in   []webui.CapsulePackage
		want string
	}{
		{nil, ""},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 62}}, ""},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 20}}, ""},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 19}}, "warn"},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 10}}, "warn"},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 9}}, "bad"},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 0}}, ""}, // 用尽档不参与
		{[]webui.CapsulePackage{{Side: "cn", Percent: 0}, {Side: "intl", Percent: 9}}, "bad"},
		{[]webui.CapsulePackage{{Side: "cn", Percent: 62}, {Side: "intl", Percent: 19}}, "warn"},
	}
	for _, c := range cases {
		if got := quotaLevel(c.in); got != c.want {
			t.Errorf("quotaLevel(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestEmbedStatsTextPaceAhead 验证 pace-ahead 时胶囊等级至少 warn：
// 62% 远没到 20% 阈值，但额度烧得比时间快（剩余% 比剩余时间% 低
// 10 个点以上），也要提前预警。Pace 缺省（bonus 包算不出）时
// 回到现有逻辑，不抬级。
func TestEmbedStatsTextPaceAhead(t *testing.T) {
	seedCapsuleRecord(t)
	ahead := func() []webui.CapsulePackage {
		return []webui.CapsulePackage{{Side: "cn", Percent: 62, Pace: embedstats.PaceAhead}}
	}
	if _, level := embedStatsText(nil, nil, ahead, nil); level != "warn" {
		t.Errorf("pace-ahead 时胶囊等级应至少 warn，得到 %q", level)
	}
	// 62% + Pace 缺省：不抬级。
	none := func() []webui.CapsulePackage {
		return []webui.CapsulePackage{{Side: "cn", Percent: 62}}
	}
	if _, level := embedStatsText(nil, nil, none, nil); level != "" {
		t.Errorf("Pace 缺省时胶囊等级应保持现有逻辑（空），得到 %q", level)
	}
}

// TestEmbedStatsTextDoubleRecordIsNotLocal 钉住胶囊侧的同一条规矩：
// 网关请求会被记两遍，本地那条晚 2 秒；按老逻辑会判成"国内自带直连"，
// 中段的速率也就丢了（2026-11-30 实测）。
func TestEmbedStatsTextDoubleRecordIsNotLocal(t *testing.T) {
	now := time.Now()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash-sg",
		PromptTokens:     120000,
		CompletionTokens: 400,
		TotalTokens:      120400,
		StatusCode:       200,
		IsStream:         true,
		DurationMs:       4000,
		TTFTMs:           1000,
		Timestamp:        now,
	})

	// 同一轮，daemon 读会话文件生成的本地记录（晚 2 秒、token 数相同）。
	m := &sessiontelemetry.SessionMetric{
		Model:            "Deepseek-V4.1-Flash（国际 · 0.11x）",
		Side:             "cn",
		Timestamp:        now.Add(2 * time.Second),
		PromptTokens:     120000,
		CompletionTokens: 400,
		TotalTokens:      120400,
	}
	text, _ := embedStatsTextFrom(gatewayaudit.Default().GetSummary(5), m, nil, nil, embedstats.NewLastHold[lastSample]())
	if strings.Contains(text, "120k") == false {
		t.Fatalf("应显示 120k，得到 %q", text)
	}
	// 判成直连时中段是模型名；判成网关时中段是速率。这里断言没被当成直连。
	if strings.Contains(text, "国际 · 0.11x") {
		t.Errorf("同一轮不该被标成国内自带直连，得到 %q", text)
	}

	// 上下文超过 256k 时胶囊要直接说"建议开新对话"。
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested: "deepseek-v4.1-flash-sg", PromptTokens: 300000, CompletionTokens: 40,
		TotalTokens: 300040, StatusCode: 200, IsStream: true, DurationMs: 5000, TTFTMs: 4000,
		Timestamp: time.Now(),
	})
	text, level := embedStatsText(nil, nil, nil, nil)
	if !strings.Contains(text, "建议开新对话") {
		t.Errorf("300k 时应提示开新对话，得到 %q", text)
	}
	if level != "warn" {
		t.Errorf("300k 应为 warn 等级，得到 %q", level)
	}
}
