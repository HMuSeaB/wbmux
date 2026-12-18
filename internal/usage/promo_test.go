package usage

import (
	"encoding/json"
	"strconv"
	"testing"
)

// TestApplyFreeNowIgnoresSchedule 钉住 2026-12-15 的教训：
// 活动时间（validFrom / validUntil）只是官方给的提醒，不能拿本地时钟
// 去判死活。这一条把 validUntil 设成早已过去的时刻，活动仍是 enabled、
// factor 仍是 0，就必须仍然算 FreeNow——否则到期后「官方没下线但本地
// 先判死了」，用户看到的就是「模型忽然没了，只剩 0.11x」。
func TestApplyFreeNowIgnoresSchedule(t *testing.T) {
	models := []LiveModel{
		{ID: "deepseek-v4.1-flash", Rate: 0},
		{ID: "deepseek-v4.1-flash-sg", Rate: 0.11},
	}
	var p livePromoRaw
	raw := `{"enabled":true,"modelIds":["deepseek-v4.1-flash"],"discount":{"factor":0},` +
		`"schedule":{"timezone":"Asia/Shanghai","validFrom":"2026-12-01T00:00:00+08:00","validUntil":"2020-01-01T00:00:00+08:00"}}`
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("原文应能解开: %v", err)
	}
	applyFreeNow(models, []livePromoRaw{p})

	byID := map[string]LiveModel{}
	for _, m := range models {
		byID[m.ID] = m
	}
	if !byID["deepseek-v4.1-flash"].FreeNow {
		t.Error("时间窗已过但活动仍 enabled —— 不该用时间判死，应继续标 FreeNow")
	}
	if byID["deepseek-v4.1-flash-sg"].FreeNow {
		t.Error("没被活动覆盖的付费模型不该被标免费")
	}
}

// TestApplyFreeNowFollowsEnabledFlag 活动真下线时的判据是官方状态本身：
// enabled=false 或折扣因子不再是 0 → 不再免费。
func TestApplyFreeNowFollowsEnabledFlag(t *testing.T) {
	promo := func(enabled bool, factor float64) livePromoRaw {
		var p livePromoRaw
		raw := `{"enabled":` + strconv.FormatBool(enabled) + `,"modelIds":["deepseek-v4.1-flash"],` +
			`"discount":{"factor":` + strconv.FormatFloat(factor, 'f', -1, 64) + `}}`
		_ = json.Unmarshal([]byte(raw), &p)
		return p
	}

	// 官方 disabled → 失效
	models := []LiveModel{{ID: "deepseek-v4.1-flash", Rate: 1}}
	applyFreeNow(models, []livePromoRaw{promo(false, 0)})
	if models[0].FreeNow {
		t.Error("enabled=false 不该再标 FreeNow")
	}

	// 折扣因子不再是 0 → 失效
	models = []LiveModel{{ID: "deepseek-v4.1-flash", Rate: 1}}
	applyFreeNow(models, []livePromoRaw{promo(true, 0.5)})
	if models[0].FreeNow {
		t.Error("factor!=0 不该再标 FreeNow")
	}
}

// TestLivePromoDecodeKeepsSchedule 钉住原始响应的结构能解出来——
// 时间字段仍要原样透传给界面当「至 X 日」的提醒用，解码不能坏。
func TestLivePromoDecodeKeepsSchedule(t *testing.T) {
	var p livePromoRaw
	raw := `{"enabled":true,"modelIds":["deepseek-v4.1-flash"],"discount":{"factor":0},"schedule":{"timezone":"Asia/Shanghai","validFrom":"2026-12-01T00:00:00+08:00","validUntil":"2026-12-15T00:00:00+08:00"}}`
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("原文应能解开: %v", err)
	}
	if p.Schedule.Timezone != "Asia/Shanghai" {
		t.Errorf("timezone 应被解出，得到 %q", p.Schedule.Timezone)
	}
	if p.Schedule.ValidUntil != "2026-12-15T00:00:00+08:00" {
		t.Errorf("validUntil 应原样保留，得到 %q", p.Schedule.ValidUntil)
	}
	if !p.Enabled || p.Discount == nil || p.Discount.Factor == nil || *p.Discount.Factor != 0 {
		t.Errorf("enabled/factor 应被解出，得到 enabled=%v discount=%+v", p.Enabled, p.Discount)
	}
}

// TestApplyFreeNowIgnoresLabelOnlyPromo 钉住 2026-12-16 的教训：
// 国内新版配置里「夜间折扣白天提示」「限时折扣」等活动的 discount 直接是
// null（只有 badge 标签）。老代码把缺失的 factor 解成 0，导致 glm-5.2、
// deepseek-v4.1-flash、deepseek-v4-pro、space-bunny 这些收费模型被误标免费。
// 只有 discount 非空且显式写出 factor=0 才算免费。
func TestApplyFreeNowIgnoresLabelOnlyPromo(t *testing.T) {
	models := []LiveModel{
		{ID: "glm-5.2", Rate: 0.79},
		{ID: "deepseek-v4.1-flash", Rate: 0.11},
		{ID: "deepseek-v4-pro", Rate: 0.51},
		{ID: "space-bunny", Rate: 0.08},
		{ID: "hy4flash-free", Rate: 0},
	}
	raw := `[
		{"id":"glm-52-night-discount-daytime-badge","enabled":true,"modelIds":["glm-5.2"],"badge":{"label":"夜间折扣"},"discount":null},
		{"id":"ds-discount-daytime-badge","enabled":true,"modelIds":["deepseek-v4.1-flash","deepseek-v4-pro"],"badge":{"label":"夜间折扣"}},
		{"id":"space-bunny-discount","enabled":true,"modelIds":["space-bunny"],"badge":{"label":"限时折扣"},"discount":null},
		{"id":"hy4-flash-free-trial-202612","enabled":true,"modelIds":["hy4flash-free"],"badge":{"label":"限时免费"},"discount":{"discountedCredits":"0x","displayMode":"replace","factor":0}}
	]`
	var promos []livePromoRaw
	if err := json.Unmarshal([]byte(raw), &promos); err != nil {
		t.Fatalf("活动原文应能解开: %v", err)
	}
	applyFreeNow(models, promos)

	for _, m := range models {
		if m.ID == "hy4flash-free" {
			if !m.FreeNow {
				t.Error("hy4flash-free 带 discount.factor=0，必须标 FreeNow")
			}
			continue
		}
		if m.FreeNow {
			t.Errorf("%s 只是折扣/标签活动（discount 为空或缺 factor），不该标成免费（FreeLabel=%q）", m.ID, m.FreeLabel)
		}
	}
}
