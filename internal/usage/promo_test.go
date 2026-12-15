package usage

import (
	"encoding/json"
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
	promos := []livePromoRaw{{
		Enabled:  true,
		ModelIDs: []string{"deepseek-v4.1-flash"},
		Discount: struct {
			Factor float64 `json:"factor"`
		}{Factor: 0},
		Schedule: struct {
			Timezone   string `json:"timezone"`
			ValidFrom  string `json:"validFrom"`
			ValidUntil string `json:"validUntil"`
		}{Timezone: "Asia/Shanghai", ValidFrom: "2026-12-01T00:00:00+08:00", ValidUntil: "2020-01-01T00:00:00+08:00"},
	}}
	applyFreeNow(models, promos)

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
		raw, _ := json.Marshal(map[string]any{
			"enabled":  enabled,
			"modelIds": []string{"deepseek-v4.1-flash"},
			"discount": map[string]any{"factor": factor},
		})
		_ = json.Unmarshal(raw, &p)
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
	if !p.Enabled || p.Discount.Factor != 0 {
		t.Errorf("enabled/factor 应被解出，得到 enabled=%v factor=%v", p.Enabled, p.Discount.Factor)
	}
}
