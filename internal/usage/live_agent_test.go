package usage

import (
	"testing"

	"github.com/HMuSeaB/wbmux/internal/variant"
)

// TestFilterSelectableAgentModelsCLI 钉住新版配置的模型选择器来源：
// /v3/config 的 models 含内部/实验模型，模型选择器只展示 agents 中 cli 引用的模型。
func TestFilterSelectableAgentModelsCLI(t *testing.T) {
	models := []LiveModel{
		{ID: "hy4flash-free"}, {ID: "kimi-k3.1-pro"}, {ID: "glm-5.4"},
		{ID: "hy4ctrl"}, {ID: "hy4dev1128a-exp1"}, {ID: "codewise-completions"},
	}
	agents := []liveAgentRaw{
		{Name: "cli", Models: []string{"hy4flash-free", "kimi-k3.1-pro", "glm-5.4"}},
		{Name: "compact", Models: []string{"hy4ctrl"}},
		{Name: "promptHookEvaluator", Models: []string{"lite"}},
	}
	for _, side := range []variant.ID{variant.CN, variant.Intl} {
		got := filterSelectableAgentModels(models, side, agents)
		want := map[string]bool{"hy4flash-free": true, "kimi-k3.1-pro": true, "glm-5.4": true}
		if len(got) != len(want) {
			t.Fatalf("%s: 期望过滤出 %d 个可选模型，得到 %d 个：%+v", side, len(want), len(got), got)
		}
		for _, m := range got {
			if !want[m.ID] {
				t.Errorf("%s: 不应保留非模型选择器模型 %q", side, m.ID)
			}
		}
	}
}

// TestFilterSelectableAgentModelsLegacyCN 旧版国内配置没有 cli agent 时，
// 退回主对话 craft / ask / plan 引用的集合。
func TestFilterSelectableAgentModelsLegacyCN(t *testing.T) {
	models := []LiveModel{
		{ID: "auto"}, {ID: "kimi-k3.1-pro"}, {ID: "minimax-m4"},
		{ID: "codewise-completions"}, {ID: "completion-gf"},
		{ID: "default-1.1"}, {ID: "hunyuan-3b"},
	}
	agents := []liveAgentRaw{
		{Name: "craft", Models: []string{"auto", "kimi-k3.1-pro", "minimax-m4"}},
		{Name: "ask", Models: []string{"kimi-k3.1-pro", "minimax-m4"}},
		{Name: "plan", Models: []string{"kimi-k3.1-pro"}},
		{Name: "CodeCompletion", Models: []string{"codewise-completions"}},
		{Name: "CommitMessage", Models: []string{"completion-gf", "hunyuan-3b"}},
	}
	got := filterSelectableAgentModels(models, variant.CN, agents)
	want := map[string]bool{"auto": true, "kimi-k3.1-pro": true, "minimax-m4": true}
	if len(got) != len(want) {
		t.Fatalf("期望过滤出 %d 个主对话模型，得到 %d 个：%+v", len(want), len(got), got)
	}
	for _, m := range got {
		if !want[m.ID] {
			t.Errorf("不应保留非主对话模型 %q", m.ID)
		}
	}
}

// TestFilterSelectableAgentModelsFallback 缺 agents / 无匹配时退回原清单，
// 不能因为结构变化把模型列表清空。
func TestFilterSelectableAgentModelsFallback(t *testing.T) {
	models := []LiveModel{{ID: "hy4flash-free"}, {ID: "quick-answer"}, {ID: "gpt-6-astra"}}

	if got := filterSelectableAgentModels(models, variant.CN, nil); len(got) != 3 {
		t.Errorf("无 agents 时应退回原清单，期望 3 个，得到 %d 个", len(got))
	}
	if got := filterSelectableAgentModels(models, variant.CN, []liveAgentRaw{{Name: "CodeCompletion", Models: []string{"x"}}}); len(got) != 3 {
		t.Errorf("无主对话 agent 时应退回原清单，期望 3 个，得到 %d 个", len(got))
	}
	if got := filterSelectableAgentModels(models, variant.CN, []liveAgentRaw{{Name: "cli", Models: []string{"not-in-list"}}}); len(got) != 3 {
		t.Errorf("过滤结果为空时应退回原清单，期望 3 个，得到 %d 个", len(got))
	}
	if got := filterSelectableAgentModels(models, variant.Intl, []liveAgentRaw{{Name: "craft", Models: []string{"hy4flash-free"}}}); len(got) != 3 {
		t.Errorf("国际版无 cli agent 时不应走国内旧兜底，期望 3 个，得到 %d 个", len(got))
	}
}
