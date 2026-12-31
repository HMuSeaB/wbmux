package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/embedstats"
	"github.com/HMuSeaB/wbmux/internal/gatewayaudit"
	"github.com/HMuSeaB/wbmux/internal/sessiontelemetry"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// TestMainSubscriptionPackage 钉住主包的挑法：kind=="subscription" 里
// DeductPriority 最小的那个；bonus 包不算；算不出百分比的不要。
func TestMainSubscriptionPackage(t *testing.T) {
	sub := usage.LivePackage{Kind: "subscription", Total: 100, Remain: 62.5, DeductPriority: 1}
	bonus := usage.LivePackage{Kind: "bonus", Total: 50, Remain: 50, DeductPriority: 2}
	sub2 := usage.LivePackage{Kind: "subscription", Total: 200, Remain: 10, DeductPriority: 2}

	acc := &usage.LiveAccount{OK: true, Packages: []usage.LivePackage{bonus, sub2, sub}}
	got := mainSubscriptionPackage(acc)
	if got == nil || got.Total != 100 {
		t.Fatalf("应挑 DeductPriority 最小的订阅包，得到 %+v", got)
	}

	// 只有 bonus 包 → 没有主包，不显示 0%
	if got := mainSubscriptionPackage(&usage.LiveAccount{OK: true, Packages: []usage.LivePackage{bonus}}); got != nil {
		t.Errorf("没有订阅包时应返回 nil，得到 %+v", got)
	}
	// Total<=0 算不出百分比 → 不要
	if got := mainSubscriptionPackage(&usage.LiveAccount{OK: true, Packages: []usage.LivePackage{
		{Kind: "subscription", Total: 0, Remain: 0, DeductPriority: 1},
	}}); got != nil {
		t.Errorf("Total<=0 时应返回 nil，得到 %+v", got)
	}
	// 账号本身不可用 → 不要
	if got := mainSubscriptionPackage(&usage.LiveAccount{OK: false, Packages: []usage.LivePackage{sub}}); got != nil {
		t.Errorf("账号不可用时应返回 nil，得到 %+v", got)
	}
	if got := mainSubscriptionPackage(nil); got != nil {
		t.Errorf("nil 账号应返回 nil，得到 %+v", got)
	}
}

// TestEmbedStatsQuotaSegment 钉住 /api/embed/stats 的 quota 段：
// last.model 的限流态 + 两档主包余量。同一档里订阅包和赠送包合并成一行
// （2026-11-20：只认订阅包会让国际档显示 0%，赠送额度被吞掉）；
// 只有赠送包的档位也要出现，不能整档消失。
func TestEmbedStatsQuotaSegment(t *testing.T) {
	s := newQuotaTestServer(t)
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{
			"cn": {
				OK: true,
				Packages: []usage.LivePackage{
					{Kind: "subscription", Total: 100, Remain: 62.5, DeductPriority: 1, ExpiryRuleZh: "每月 1 日重置（月底清零更新）"},
					{Kind: "bonus", Total: 50, Remain: 50, DeductPriority: 2, ExpiryRuleZh: "发放起 30 天有效（到期清零）"},
				},
			},
			// intl 只有 bonus 包 → 该档不渲染
			"intl": {
				OK:       true,
				Packages: []usage.LivePackage{{Kind: "bonus", Total: 50, Remain: 50, DeductPriority: 2}},
			},
		}
	}
	// 代理亲眼见到的限流：恢复时刻写到 2099 年，保证测试跑的时候还没过
	s.observe("deepseek-v4.1-flash", http.StatusTooManyRequests,
		"usage exceeds frequency limit, but don't worry, your usage will reset at 2099-01-01 22:18:43 UTC+8, alternatively, you can switch to the other models")
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash",
		PromptTokens:     260000,
		CompletionTokens: 50,
		TotalTokens:      260050,
		StatusCode:       200,
		DurationMs:       1000,
		TTFTMs:           200,
		IsStream:         true,
		Timestamp:        time.Now(),
	})

	req := httptest.NewRequest(http.MethodGet, "/api/embed/stats", nil)
	rec := httptest.NewRecorder()
	s.handleEmbedStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("handleEmbedStats 应返回 200，得到 %d", rec.Code)
	}
	var resp struct {
		Last struct {
			Model string `json:"model"`
		} `json:"last"`
		Quota *struct {
			Model *struct {
				Model     string `json:"model"`
				State     string `json:"state"`
				UntilText string `json:"untilText"`
			} `json:"model"`
			Packages []struct {
				Side      string  `json:"side"`
				Percent   float64 `json:"percent"`
				CycleText string  `json:"cycleText"`
			} `json:"packages"`
		} `json:"quota"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应无法解析: %v", err)
	}
	if resp.Quota == nil {
		t.Fatal("quota 段缺失")
	}
	if resp.Quota.Model == nil || resp.Quota.Model.State != "rate_limited" ||
		resp.Quota.Model.Model != "deepseek-v4.1-flash" {
		t.Errorf("quota.model 应为 deepseek-v4.1-flash 的限流记录，得到 %+v", resp.Quota.Model)
	}
	// 国内有订阅包、国际只有赠送包——两档都要出现：赠送包同样是额度，
	// 只认订阅包会让纯赠送包账号（国内）整档消失。
	if len(resp.Quota.Packages) != 2 {
		t.Fatalf("两档都应有额度行，得到 %d 行 %+v", len(resp.Quota.Packages), resp.Quota.Packages)
	}
	pkg := resp.Quota.Packages[0]
	// 订阅 100（余 62.5）+ 赠送 50（余 50）= 150 里还剩 112.5 → 75%。
	// 周期文案取订阅包的（赠送包没有可靠到期规则）。
	if pkg.Side != "cn" || pkg.Percent != 75 || pkg.CycleText != "每月 1 日重置（月底清零更新）" {
		t.Errorf("国内包应为 cn/75%%/每月 1 日重置，得到 %+v", pkg)
	}
	if il := resp.Quota.Packages[1]; il.Side != "intl" || il.Percent != 100 {
		t.Errorf("国际档赠送包应为 intl/100%%，得到 %+v", il)
	}
}

// TestServeEmbedLast 钉住面板侧兜底：新记录替换旧记录、nil 时给兜底且
// 年龄按兜底时间戳重算、满 120 分钟变 idle；holder 为 nil 时不兜底。
func TestServeEmbedLast(t *testing.T) {
	now := time.Now()
	s := &Server{lastHold: embedstats.NewLastHold[embedLastStats]()}

	got := s.serveEmbedLast(&embedLastStats{Model: "Kimi-K3.1-Pro", PromptTokens: 61000}, now)
	if got == nil || got.Model != "Kimi-K3.1-Pro" || got.Freshness != "fresh" {
		t.Fatalf("新记录应原样给出且为 fresh，得到 %+v", got)
	}
	// nil candidate → 兜底，AgeSec 重算为约 0 秒
	got = s.serveEmbedLast(nil, time.Time{})
	if got == nil || got.Model != "Kimi-K3.1-Pro" {
		t.Fatalf("nil candidate 应给兜底，得到 %+v", got)
	}
	if got.AgeSec < 0 || got.AgeSec > 5 {
		t.Errorf("兜底 AgeSec 应为约 0 秒，得到 %d", got.AgeSec)
	}
	// 更旧的 candidate 不替换兜底
	got = s.serveEmbedLast(&embedLastStats{Model: "old", PromptTokens: 1000}, now.Add(-time.Hour))
	if got == nil || got.Model != "Kimi-K3.1-Pro" {
		t.Errorf("旧 candidate 不应替换兜底，得到 %+v", got)
	}
	// 更新的 candidate 替换兜底
	got = s.serveEmbedLast(&embedLastStats{Model: "DeepSeek-V4.1-Flash", PromptTokens: 62000}, now.Add(time.Minute))
	if got == nil || got.Model != "DeepSeek-V4.1-Flash" {
		t.Errorf("新 candidate 应替换兜底，得到 %+v", got)
	}

	// 121 分钟前的兜底 → idle；40 分钟前 → aged
	sOld := &Server{lastHold: embedstats.NewLastHold[embedLastStats]()}
	sOld.serveEmbedLast(&embedLastStats{Model: "Kimi-K3.1-Pro", PromptTokens: 61000}, now.Add(-121*time.Minute))
	if got := sOld.serveEmbedLast(nil, time.Time{}); got == nil || got.Freshness != "idle" {
		t.Errorf("121 分钟前的兜底应判 idle，得到 %+v", got)
	}
	sAged := &Server{lastHold: embedstats.NewLastHold[embedLastStats]()}
	sAged.serveEmbedLast(&embedLastStats{Model: "Kimi-K3.1-Pro", PromptTokens: 61000}, now.Add(-40*time.Minute))
	if got := sAged.serveEmbedLast(nil, time.Time{}); got == nil || got.Freshness != "aged" {
		t.Errorf("40 分钟前的兜底应判 aged，得到 %+v", got)
	}

	// holder 为 nil（测试直接拼的 Server）时不兜底
	bare := &Server{}
	if got := bare.serveEmbedLast(&embedLastStats{Model: "x"}, now); got == nil || got.Model != "x" {
		t.Errorf("nil holder 应原样返回 candidate，得到 %+v", got)
	}
	if got := bare.serveEmbedLast(nil, time.Time{}); got != nil {
		t.Errorf("nil holder + nil candidate 应返回 nil，得到 %+v", got)
	}
}

// TestEmbedStatsHoldEndToEnd 走一遍 handleEmbedStats 的兜底全流程：
// 遥测有新鲜记录 → last 正常；把会话文件改写成只有填充行（模拟新一轮
// 生成中旧记录被挤出窗口、新用量未落盘）→ last 仍是上一条，不跌回空闲；
// 再写入更新的记录 → last 被替换。
func TestEmbedStatsHoldEndToEnd(t *testing.T) {
	// 测试二进制里 Default() 不落盘，Clear 只清内存，不动用户真实日志。
	gatewayaudit.Default().Clear()

	tmpDir := t.TempDir()
	sessDir := filepath.Join(tmpDir, ".workbuddy", "projects", "proj1")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(sessDir, "session.jsonl")
	writeUsage := func(model string, prompt int, ts time.Time) {
		t.Helper()
		line := fmt.Sprintf(`{"id":"u1","timestamp":%d,"providerData":{"requestModelName":%q,"rawUsage":{"prompt_tokens":%d,"completion_tokens":120,"total_tokens":%d}}}`+"\n",
			ts.UnixMilli(), model, prompt, prompt+120)
		if err := os.WriteFile(sessFile, []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	callStats := func(s *Server) (model, freshness string, prompt int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/embed/stats", nil)
		rec := httptest.NewRecorder()
		s.handleEmbedStats(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("handleEmbedStats 应返回 200，得到 %d", rec.Code)
		}
		var resp struct {
			Last *struct {
				Model        string `json:"model"`
				PromptTokens int    `json:"promptTokens"`
				Freshness    string `json:"freshness"`
			} `json:"last"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("响应无法解析: %v", err)
		}
		if resp.Last == nil {
			return "", "", 0
		}
		return resp.Last.Model, resp.Last.Freshness, resp.Last.PromptTokens
	}

	s := newQuotaTestServer(t)
	s.lastHold = embedstats.NewLastHold[embedLastStats]()
	s.opts.Probe = &variant.Probe{Home: tmpDir}
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}

	now := time.Now()
	writeUsage("Kimi-K3.1-Pro", 61000, now)
	if model, freshness, prompt := callStats(s); model != "Kimi-K3.1-Pro" || freshness != "fresh" || prompt != 61000 {
		t.Fatalf("第一次应拿到新鲜记录，得到 %q/%q/%d", model, freshness, prompt)
	}

	// 模拟生成中：日志里只剩填充行（不含 usage/tokens 关键字），遥测返回 nil
	filler := ""
	for i := 0; i < 200; i++ {
		filler += `{"type":"thought","text":"thinking very hard, filling the log line by line..."}` + "\n"
	}
	if err := os.WriteFile(sessFile, []byte(filler), 0o644); err != nil {
		t.Fatal(err)
	}
	if model, freshness, prompt := callStats(s); model != "Kimi-K3.1-Pro" || prompt != 61000 {
		t.Fatalf("遥测 miss 时应兜底上一条，得到 %q/%q/%d", model, freshness, prompt)
	}

	// 更新的记录一到就替换兜底
	writeUsage("DeepSeek-V4.1-Flash", 62000, time.Now())
	if model, _, prompt := callStats(s); model != "DeepSeek-V4.1-Flash" || prompt != 62000 {
		t.Fatalf("新记录应替换兜底，得到 %q/%d", model, prompt)
	}
}

// TestEmbedStatsQuotaSegmentEmpty 没数据时 quota 段整个省略，
// 前端不渲染，绝不显示 0%。
func TestEmbedStatsQuotaSegmentEmpty(t *testing.T) {
	s := newQuotaTestServer(t)
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}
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

	req := httptest.NewRequest(http.MethodGet, "/api/embed/stats", nil)
	rec := httptest.NewRecorder()
	s.handleEmbedStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("handleEmbedStats 应返回 200，得到 %d", rec.Code)
	}
	var resp struct {
		Quota *struct {
			Model    any `json:"model"`
			Packages any `json:"packages"`
		} `json:"quota"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应无法解析: %v", err)
	}
	if resp.Quota != nil {
		t.Errorf("没数据时 quota 段应省略，得到 %+v", resp.Quota)
	}
}

// TestCapsulePackages 钉住胶囊常驻段的数据面：各档主包余量百分比，
// 国内在前、国际在后；百分比四舍五入到整数（面板保留一位小数）；
// 没数据的档位不出现，绝不返回 0%。
func TestCapsulePackages(t *testing.T) {
	accounts := func(cn, intl *usage.LiveAccount) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{"cn": cn, "intl": intl}
	}
	sub := func(total, remain float64) usage.LivePackage {
		return usage.LivePackage{Kind: "subscription", Total: total, Remain: remain, DeductPriority: 1}
	}

	s := newQuotaTestServer(t)
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return accounts(
			&usage.LiveAccount{OK: true, Packages: []usage.LivePackage{sub(100, 62)}},
			&usage.LiveAccount{OK: true, Packages: []usage.LivePackage{sub(200, 82)}},
		)
	}
	got := s.CapsulePackages()
	if len(got) != 2 || got[0] != (CapsulePackage{Side: "cn", Percent: 62}) ||
		got[1] != (CapsulePackage{Side: "intl", Percent: 41}) {
		t.Fatalf("两边有数据时应为 [{cn 62} {intl 41}]，得到 %+v", got)
	}

	// 整数四舍五入：面板 62.5%，胶囊 63%
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return accounts(
			&usage.LiveAccount{OK: true, Packages: []usage.LivePackage{sub(100, 62.5)}},
			nil,
		)
	}
	got = s.CapsulePackages()
	if len(got) != 1 || got[0] != (CapsulePackage{Side: "cn", Percent: 63}) {
		t.Errorf("62.5%% 应四舍五入为 63，且只有国内档，得到 %+v", got)
	}

	// 订阅包 Total<=0 时退到赠送包（赠送包也是额度）；两边都没有可用包才为空。
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return accounts(
			&usage.LiveAccount{OK: false, Packages: []usage.LivePackage{sub(100, 62)}},
			&usage.LiveAccount{OK: true, Packages: []usage.LivePackage{
				{Kind: "subscription", Total: 0, Remain: 0, DeductPriority: 1},
				{Kind: "bonus", Total: 50, Remain: 50, DeductPriority: 2},
			}},
		)
	}
	if got := s.CapsulePackages(); len(got) != 1 || got[0].Side != "intl" || got[0].Percent != 100 {
		t.Errorf("应退到国际档赠送包 100%%，得到 %+v", got)
	}
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return accounts(&usage.LiveAccount{OK: false}, &usage.LiveAccount{OK: true})
	}
	if got := s.CapsulePackages(); len(got) != 0 {
		t.Errorf("两边都无可用包时应返回空，得到 %+v", got)
	}
}

// TestMainPackageMergesBonus 验证纯赠送包账号（国内正是这种）把多张卡
// 合并成一个主包：余额求和、到期取最早那张。只认订阅包会让整个国内档消失。
// TestMainPackageKeepsCycleStartTime 验证合并主包时订阅包的周期起点
// 不丢：第一张是 bonus、订阅包在后时，旧代码只抄了 CycleEndTime，
// 起点丢了，pace 就永远算不出。
func TestMainPackageKeepsCycleStartTime(t *testing.T) {
	now := time.Now()
	start := now.Add(-15 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	end := now.Add(15 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	acc := &usage.LiveAccount{OK: true, Packages: []usage.LivePackage{
		{Kind: "bonus", Total: 500, Remain: 500, DeductPriority: 2},
		{Kind: "subscription", Total: 100, Remain: 62, DeductPriority: 1, CycleStartTime: start, CycleEndTime: end},
	}}
	got := mainPackage(acc)
	if got == nil {
		t.Fatal("应有主包")
	}
	if got.CycleStartTime != start || got.CycleEndTime != end {
		t.Errorf("合并主包应保留订阅包的周期起止，得到 start=%q end=%q", got.CycleStartTime, got.CycleEndTime)
	}
}

// TestQuotaCycle 钉住 pace 的算口：订阅周期起止都齐全、且 now 落在
// 周期内才算；bonus 包没有起点、周期已过/未到，都返回 ok=false，
// 调用方把字段留空、不编数字。
func TestQuotaCycle(t *testing.T) {
	now := time.Now()
	cycle := func(start, end time.Time) *usage.LivePackage {
		return &usage.LivePackage{
			CycleStartTime: start.Format("2006-01-02 15:04:05"),
			CycleEndTime:   end.Format("2006-01-02 15:04:05"),
		}
	}
	// 30 天周期，走了 10 天：还剩 2/3 时间。
	sub := cycle(now.Add(-10*24*time.Hour), now.Add(20*24*time.Hour))
	tl, pace, ok := quotaCycle(sub, now, 62)
	if !ok || tl < 66 || tl > 67.5 || pace != "on" {
		t.Errorf("62%% vs 66.7%% 时间应为 on，得到 timeLeft=%.1f pace=%q ok=%v", tl, pace, ok)
	}
	if _, pace, _ := quotaCycle(sub, now, 50); pace != "ahead" {
		t.Errorf("50%% vs 66.7%% 时间应为 ahead，得到 %q", pace)
	}
	if _, pace, _ := quotaCycle(sub, now, 80); pace != "under" {
		t.Errorf("80%% vs 66.7%% 时间应为 under，得到 %q", pace)
	}

	// 缺起点：算不出。
	if _, _, ok := quotaCycle(&usage.LivePackage{CycleEndTime: now.Add(20 * 24 * time.Hour).Format("2006-01-02 15:04:05")}, now, 62); ok {
		t.Error("缺 CycleStartTime 时 quotaCycle 应返回 ok=false")
	}
	// 起止颠倒、已过期、未开始：都算不出。
	if _, _, ok := quotaCycle(cycle(now.Add(20*24*time.Hour), now.Add(-10*24*time.Hour)), now, 62); ok {
		t.Error("起止颠倒时 quotaCycle 应返回 ok=false")
	}
	if _, _, ok := quotaCycle(cycle(now.Add(-30*24*time.Hour), now.Add(-time.Hour)), now, 62); ok {
		t.Error("周期已过时 quotaCycle 应返回 ok=false")
	}
	if _, _, ok := quotaCycle(cycle(now.Add(time.Hour), now.Add(30*24*time.Hour)), now, 62); ok {
		t.Error("周期未开始时 quotaCycle 应返回 ok=false")
	}
	if _, _, ok := quotaCycle(nil, now, 62); ok {
		t.Error("无订阅包时 quotaCycle 应返回 ok=false")
	}
}

// TestEmbedQuotaForPace 验证面板行上的 TimeLeftPct / Pace：
// 订阅包周期可算时下发，bonus 合并包缺省（0 / ""），前端不画 rail。
func TestEmbedQuotaForPace(t *testing.T) {
	now := time.Now()
	start := now.Add(-15 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	end := now.Add(15 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	s := newQuotaTestServer(t)
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{
			"cn": {OK: true, Packages: []usage.LivePackage{
				{Kind: "subscription", Total: 100, Remain: 62, DeductPriority: 1, CycleStartTime: start, CycleEndTime: end},
			}},
			"intl": {OK: true, Packages: []usage.LivePackage{
				{Kind: "bonus", Total: 50, Remain: 50, DeductPriority: 1, ExpiresAtMs: now.Add(20 * 24 * time.Hour).UnixMilli()},
			}},
		}
	}
	q := s.embedQuotaFor("")
	if q == nil || len(q.Packages) != 2 {
		t.Fatalf("应有两档，得到 %+v", q)
	}
	cn := q.Packages[0]
	if cn.Side != "cn" {
		t.Fatalf("第一档应为 cn，得到 %+v", cn)
	}
	// 30 天周期走了 15 天：还剩约 50% 时间；62% 余量比时间多 12 个点 → under。
	if cn.TimeLeftPct < 49 || cn.TimeLeftPct > 51 {
		t.Errorf("cn TimeLeftPct 应≈50，得到 %.2f", cn.TimeLeftPct)
	}
	if cn.Pace != "under" {
		t.Errorf("cn Pace 应为 under，得到 %q", cn.Pace)
	}
	intl := q.Packages[1]
	if intl.TimeLeftPct != 0 || intl.Pace != "" {
		t.Errorf("bonus 档 TimeLeftPct/Pace 应缺省，得到 %.2f/%q", intl.TimeLeftPct, intl.Pace)
	}
}

// TestCapsulePackagesPace 验证胶囊段的 Pace：订阅周期可算时带上，
// bonus 档缺省；文案格式不动（仍是"国62%·际41%"，见 cmd 侧单测）。
func TestCapsulePackagesPace(t *testing.T) {
	now := time.Now()
	cycle := func(daysAgo, daysLeft int) (string, string) {
		return now.Add(-time.Duration(daysAgo) * 24 * time.Hour).Format("2006-01-02 15:04:05"),
			now.Add(time.Duration(daysLeft) * 24 * time.Hour).Format("2006-01-02 15:04:05")
	}
	s := newQuotaTestServer(t)
	start, end := cycle(20, 10)  // 还剩 1/3 时间；余量 62% → under
	start2, end2 := cycle(25, 5) // 还剩 1/6 时间；余量 5% → ahead
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{
			"cn": {OK: true, Packages: []usage.LivePackage{
				{Kind: "subscription", Total: 100, Remain: 62, DeductPriority: 1, CycleStartTime: start, CycleEndTime: end},
			}},
			"intl": {OK: true, Packages: []usage.LivePackage{
				{Kind: "subscription", Total: 100, Remain: 5, DeductPriority: 1, CycleStartTime: start2, CycleEndTime: end2},
			}},
		}
	}
	got := s.CapsulePackages()
	if len(got) != 2 {
		t.Fatalf("应有两档，得到 %+v", got)
	}
	if got[0].Pace != "under" {
		t.Errorf("cn Pace 应为 under，得到 %q", got[0].Pace)
	}
	if got[1].Pace != "ahead" {
		t.Errorf("intl Pace 应为 ahead，得到 %q", got[1].Pace)
	}

	// bonus 档：Pace 缺省。
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{
			"cn": {OK: true, Packages: []usage.LivePackage{
				{Kind: "bonus", Total: 50, Remain: 50, DeductPriority: 1, ExpiresAtMs: now.Add(20 * 24 * time.Hour).UnixMilli()},
			}},
			"intl": nil,
		}
	}
	got = s.CapsulePackages()
	if len(got) != 1 || got[0].Pace != "" {
		t.Errorf("bonus 档 Pace 应缺省，得到 %+v", got)
	}
}

func TestMainPackageMergesBonus(t *testing.T) {
	now := time.Now()
	acc := &usage.LiveAccount{OK: true, Packages: []usage.LivePackage{
		{Kind: "bonus", Total: 5715, Remain: 5190.67, ExpiresAtMs: now.Add(30 * 24 * time.Hour).UnixMilli()},
		{Kind: "bonus", Total: 500, Remain: 500, ExpiresAtMs: now.Add(20 * 24 * time.Hour).UnixMilli()},
		{Kind: "bonus", Total: 100, Remain: 100, ExpiresAtMs: now.Add(25 * 24 * time.Hour).UnixMilli()},
	}}
	got := mainPackage(acc)
	if got == nil {
		t.Fatal("纯赠送包账号应有主包")
	}
	if got.Total != 6315 || got.Remain < 5790.6 || got.Remain > 5790.8 {
		t.Errorf("应合并求和 total=6315 remain≈5790.67，得到 %+v", got)
	}
	if d := resetsInDays(got); d != 20 {
		t.Errorf("到期应取最早那张（20 天），得到 %d", d)
	}
	// 合并包是纯赠送包 → 仍按赠送包归类（面板/胶囊都靠 Kind 决定周期文案，
	// 不能因为合并就变成订阅包）。Name 不参与展示，这里不做断言。
	if got.Kind != "bonus" {
		t.Errorf("合并后仍应是 bonus 档，得到 %q", got.Kind)
	}
}

// TestResetsInDays 钉住"还剩几天清零"的口径：毫秒时间戳优先、
// CycleEndTime 兜底、已过期与无信息都返回 0（不猜）。
func TestResetsInDays(t *testing.T) {
	now := time.Now()
	if d := resetsInDays(&usage.LivePackage{ExpiresAtMs: now.Add(72 * time.Hour).UnixMilli()}); d != 3 {
		t.Errorf("3 天后到期应为 3，得到 %d", d)
	}
	if d := resetsInDays(&usage.LivePackage{ExpiresAtMs: now.Add(-time.Hour).UnixMilli()}); d != 0 {
		t.Errorf("已过期应为 0，得到 %d", d)
	}
	if d := resetsInDays(&usage.LivePackage{}); d != 0 {
		t.Errorf("无到期信息应为 0，得到 %d", d)
	}
	// CycleEndTime 兜底：50 小时向上取整为 3 天
	end := now.Add(50 * time.Hour).Format("2006-01-02 15:04:05")
	if d := resetsInDays(&usage.LivePackage{CycleEndTime: end}); d != 3 {
		t.Errorf("CycleEndTime 50 小时后应为 3，得到 %d", d)
	}
}

// TestContextLimitFor 钉住上下文上限的查询口径：归一化匹配（忽略大小写与
// 连字符）、跨档位查找、查不到返回 0（不猜）。
func TestContextLimitFor(t *testing.T) {
	s := &Server{}
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{
			"cn": {OK: true, Models: []usage.LiveModel{
				{ID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash", Ctx: 1000000},
			}},
			"intl": {OK: true, Models: []usage.LiveModel{
				{ID: "claude-3-5-sonnet", Name: "Claude 3.5 Sonnet", Ctx: 200000},
				{ID: "zero-ctx", Name: "Zero", Ctx: 0},
			}},
		}
	}

	if got := s.contextLimitFor("DeepSeek-V4.1-Flash"); got != 1000000 {
		t.Errorf("按名称精确匹配应为 1000000，得到 %d", got)
	}
	if got := s.contextLimitFor("deepseek-v4.1-flash"); got != 1000000 {
		t.Errorf("按 ID 匹配应为 1000000，得到 %d", got)
	}
	if got := s.contextLimitFor("Claude 3.5 Sonnet"); got != 200000 {
		t.Errorf("跨档位查找应为 200000，得到 %d", got)
	}
	if got := s.contextLimitFor("unknown-model"); got != 0 {
		t.Errorf("未知模型应返回 0，得到 %d", got)
	}
	if got := s.contextLimitFor(""); got != 0 {
		t.Errorf("空模型名应返回 0，得到 %d", got)
	}
	if got := s.contextLimitFor("zero-ctx"); got != 0 {
		t.Errorf("Ctx 为 0 的模型应被视为无数据，得到 %d", got)
	}
}

// TestSelectLastRecordPrefersGatewayOnDoubleRecord 钉住"指认哪条"：
// 经网关的请求会被记两遍（网关一条带速率，daemon 读会话文件一条
// Source=local），本地那条晚几秒。以前直接取最新，面板把走国际后端的
// 请求标成"本地直连 · 国内自带"（2026-11-30 实测）。
func TestSelectLastRecordPrefersGatewayOnDoubleRecord(t *testing.T) {
	now := time.Now()
	gw := gatewayaudit.Record{
		Timestamp: now, ModelRequested: "deepseek-v4.1-flash-sg",
		PromptTokens: 235450, CompletionTokens: 282, IsStream: true, StatusCode: 200,
	}
	local := gatewayaudit.Record{
		Timestamp: now.Add(2 * time.Second), ModelRequested: "Deepseek-V4.1-Flash（国际 · 0.11x）",
		PromptTokens: 235450, CompletionTokens: 282, StatusCode: 200, Source: "local",
	}

	// 账本按时间倒序：最新的 local 在前。
	got := selectLastRecord([]gatewayaudit.Record{local, gw})
	if got.Source == "local" || got.ModelRequested != "deepseek-v4.1-flash-sg" {
		t.Errorf("同一轮应取网关那条，得到 %+v", got)
	}

	// 真的直连（网关那条是很久以前的）时仍要认本地记录。
	oldGw := gw
	oldGw.Timestamp = now.Add(-5 * time.Minute)
	oldGw.PromptTokens = 1000
	if got := selectLastRecord([]gatewayaudit.Record{local, oldGw}); got.Source != "local" {
		t.Errorf("不同轮应保留本地记录，得到 %+v", got)
	}

	// token 数不同 → 不是同一轮，别硬套网关记录。
	diff := local
	diff.PromptTokens = 999999
	if got := selectLastRecord([]gatewayaudit.Record{diff, gw}); got.Source != "local" {
		t.Errorf("token 数不同不能当成同一轮，得到 %+v", got)
	}

	// 最新本来就是网关记录 → 原样返回。
	if got := selectLastRecord([]gatewayaudit.Record{gw, local}); got.Source == "local" {
		t.Errorf("网关记录在最新位置时不该被换掉，得到 %+v", got)
	}
}

// TestEmbedStatsRecentCarriesContextScale 钉住面板能拿到会话体积分级：
// 网关早就记了 overload，但以前没往面板吐，界面上看不到任何提示。
func TestEmbedStatsRecentCarriesContextScale(t *testing.T) {
	s := newQuotaTestServer(t)
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash-sg",
		PromptTokens:     350000,
		CompletionTokens: 120,
		TotalTokens:      350120,
		StatusCode:       200,
		IsStream:         true,
		DurationMs:       5000,
		TTFTMs:           4000,
		ContextScale:     "overload",
		Timestamp:        time.Now(),
	})
	req := httptest.NewRequest(http.MethodGet, "/api/embed/stats", nil)
	rec := httptest.NewRecorder()
	s.handleEmbedStats(rec, req)
	var resp struct {
		Last   map[string]any   `json:"last"`
		Recent []map[string]any `json:"recent"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应无法解析: %v", err)
	}
	if resp.Last["contextScale"] != "overload" {
		t.Errorf("last.contextScale 应为 overload，得到 %v", resp.Last["contextScale"])
	}
	if len(resp.Recent) == 0 || resp.Recent[0]["contextScale"] != "overload" {
		t.Errorf("recent[0].contextScale 应为 overload，得到 %v", resp.Recent)
	}
}

// TestEmbedStatsFusionDoesNotMistakeGatewayForLocal 钉住面板第二条融合路径：
// 会话文件里的用量比账本最新一条晚 2 秒、token 数完全相同时，那是同一轮
// 网关请求的影子记录，不是"国内自带直连"。老逻辑只看时间，会把
// deepseek-v4.1-flash-sg 标成 local/cn（2026-11-30 实测）。
func TestEmbedStatsFusionDoesNotMistakeGatewayForLocal(t *testing.T) {
	now := time.Now()
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ModelRequested:   "deepseek-v4.1-flash-sg",
		PromptTokens:     300000,
		CompletionTokens: 90,
		TotalTokens:      300090,
		StatusCode:       200,
		IsStream:         true,
		DurationMs:       5000,
		TTFTMs:           4000,
		ContextScale:     "overload",
		Timestamp:        now,
	})

	s := newQuotaTestServer(t)
	s.latestSessionFn = func() *sessiontelemetry.SessionMetric {
		return &sessiontelemetry.SessionMetric{
			Model: "Deepseek-V4.1-Flash（国际 · 0.11x）", Side: "cn",
			Timestamp:    now.Add(2 * time.Second),
			PromptTokens: 300000, CompletionTokens: 90, TotalTokens: 300090,
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/embed/stats", nil)
	rec := httptest.NewRecorder()
	s.handleEmbedStats(rec, req)
	var resp struct {
		Last map[string]any `json:"last"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应无法解析: %v", err)
	}
	if resp.Last["source"] == "local" {
		t.Errorf("同一轮不该判成直连，得到 %v", resp.Last)
	}
	if resp.Last["contextScale"] != "overload" {
		t.Errorf("应带 overload 分级，得到 %v", resp.Last["contextScale"])
	}

	// 真正的直连（token 数对不上）仍要认本地记录，并且要带分级。
	s.latestSessionFn = func() *sessiontelemetry.SessionMetric {
		return &sessiontelemetry.SessionMetric{
			Model: "DeepSeek-V4.1-Flash", Side: "cn",
			Timestamp:    now.Add(30 * time.Second),
			PromptTokens: 123456, CompletionTokens: 10, TotalTokens: 123466,
		}
	}
	rec = httptest.NewRecorder()
	s.handleEmbedStats(rec, httptest.NewRequest(http.MethodGet, "/api/embed/stats", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应无法解析: %v", err)
	}
	if resp.Last["source"] != "local" {
		t.Errorf("真直连应保留 local，得到 %v", resp.Last)
	}
	if resp.Last["contextScale"] != "heavy" {
		t.Errorf("123k 应为 heavy，得到 %v", resp.Last["contextScale"])
	}
}

// TestEmbedShowsExpiryTime 钉住"到期要显示到分钟，不能只给日期"。
//
// 2026-12-03 用户反馈：胶囊里写着"12/05 ×2"，但两张卡其实是 13:06 和 16:06
// 到期，光看日期会以为还有一整天。模板里必须：
//  1. 有把到期时刻转成"今天/明天 + HH:mm"的函数；
//  2. 24 小时内到期且仍有余额时，额外给一行提示。
//
// 这条只能断言"模板里有这些东西"——渲染逻辑在浏览器里，Go 侧看不见。
// 真机验证另做（用 headless 打开 /embed 读文本），这里防的是"顺手删掉"。
func TestEmbedShowsExpiryTime(t *testing.T) {
	raw, err := assets.ReadFile("assets/embed.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	for _, must := range []string{
		"function fmtExpiry(",
		`new Date(+m[1], +m[2] - 1, +m[3], +m[4], +m[5])`,
		`"今天 " + hhmm`,
		`"明天 " + hhmm`,
	} {
		if !strings.Contains(page, must) {
			t.Errorf("embed.html 缺少 %q：到期时刻的展示被改坏了", must)
		}
	}
	// 告警行：变量名与文案
	if !strings.Contains(page, "urgentCount") || !strings.Contains(page, "积分将清零") {
		t.Error("embed.html 缺少 24 小时内到期的提醒行")
	}
}

// TestEmbedQuotaForAttachesBonusCardsForMixedSide 钉住面板的国际赠送卡列表：
// 国际侧同时有订阅包与赠送包时，mainPackage 的 Kind 合并成 subscription，
// 旧代码因此跳过全部赠送卡，面板里"国际 · N 张卡"整块消失（2026-12-22 用户：
// WebUI 所有账号额度有、面板没有）。
func TestEmbedQuotaForAttachesBonusCardsForMixedSide(t *testing.T) {
	s := newQuotaTestServer(t)
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{
			"cn": {OK: true, Packages: []usage.LivePackage{
				{Code: "cn-bonus", Kind: "bonus", Total: 100, Remain: 50},
			}},
			"intl": {OK: true, Packages: []usage.LivePackage{
				{Code: "bonus-a", Kind: "bonus", Total: 30, Remain: 0, Used: 30},
				{Code: "sub-code", Kind: "subscription", Total: 100, Remain: 0, CycleEndTime: "2026-12-31 23:59:59"},
				{Code: "bonus-b", Kind: "bonus", Total: 25, Remain: 25},
			}},
		}
	}
	gotCodes := map[string][]string{}
	s.freeCardsFn = func(side string, codes []string) []usage.FreeCard {
		gotCodes[side] = append([]string(nil), codes...)
		if side != "intl" {
			return nil
		}
		return []usage.FreeCard{
			{Code: "bonus-a", Total: 30, Remain: 0, Used: 30, CycleEnd: "2026-12-23 04:30:59", EndMs: 1797971459000},
			{Code: "bonus-a", Total: 30, Remain: 0, Used: 30, CycleEnd: "2026-12-24 07:02:12", EndMs: 1798066932000},
			{Code: "bonus-b", Total: 25, Remain: 25, Used: 0, CycleEnd: "2026-12-31 23:59:59", EndMs: 1798732799000},
		}
	}
	q := s.embedQuotaFor("")
	if q == nil || len(q.Packages) != 2 {
		t.Fatalf("应有两档，得到 %+v", q)
	}
	intl := q.Packages[1]
	if intl.Side != "intl" || len(intl.Cards) != 3 {
		t.Fatalf("国际档应带 3 张赠送卡（含余额为 0 的未到期卡），得到 %+v", intl)
	}
	if intl.Cards[0].ExpiresAt != "2026-12-23 04:30:59" || intl.Cards[0].Remain != 0 {
		t.Errorf("23 号到期的 0 余额卡应保留: %+v", intl.Cards[0])
	}
	if intl.CycleText != "" {
		t.Errorf("有逐张卡时不应再塞订阅周期文案: %q", intl.CycleText)
	}
	// 只给 bonus 包请求明细；订阅包不送进免费卡接口。
	for _, code := range gotCodes["intl"] {
		if code == "sub-code" {
			t.Errorf("订阅包 code 不应进入 free-packages 明细请求: %v", gotCodes["intl"])
		}
	}
	if len(gotCodes["intl"]) != 2 {
		t.Errorf("国际侧应只请求两个 bonus code，得到 %v", gotCodes["intl"])
	}
}

func TestEmbedCreditGroupsHideExhausted(t *testing.T) {
	raw, err := assets.ReadFile("assets/embed.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	if !strings.Contains(page, "return g.total - g.used > 0;") {
		t.Error("面板应继续隐藏已用尽的到期组（余额为 0 的卡不占位）")
	}
	if strings.Contains(page, `fmtExpiry(g.expiresAt, now).text !== "已过期"`) {
		t.Error("面板不应把余额为 0 的未到期卡也列出")
	}
}

// TestEmbedCardBarShowsUsedShare 钉住逐张卡的进度条语义：条宽 = 已用比例，
// 与右侧「已用 / 总量」同向（2026-12-31 用户：286/375 已用 76%，旧条按剩余
// 画只有 24%，看着像没怎么用）；低额度告警仍按剩余比例判断。
func TestEmbedCardBarShowsUsedShare(t *testing.T) {
	raw, err := assets.ReadFile("assets/embed.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	for _, want := range []string{
		"var usedPct = 100 - remainPct;",
		`cf.style.width = usedPct + "%";`,
		`if (remainPct < 20) cf.className = "low";`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("面板逐张卡进度条应显示已用比例（与「已用 / 总量」同向），缺少：%q", want)
		}
	}
}

// TestUsagePanelQuotaBarsUseUsedShare 钉住大面板三处积分包条的口径：条宽 =
// 已用比例、文字「已用 / 总量」，与小面板逐张卡一致（2026-12-31 用户：
// 按剩余画时剩 94% 的条快满、剩 23% 的条很短，逻辑不通）。
func TestUsagePanelQuotaBarsUseUsedShare(t *testing.T) {
	raw, err := assets.ReadFile("assets/js/08-usage.js")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	for _, want := range []string{
		"积分包用量",
		"国际积分包用量",
		`"已用 " + formatCreditNum(used)`,
		`(p.total || 0) - (p.remain || 0)`,
		`"积分包合计已用 "`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("大面板积分包条应按已用比例绘制（与「已用 / 总量」同向），缺少：%q", want)
		}
	}
}
