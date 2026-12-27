package doctor

import (
	"strings"
	"testing"
)

// Issue #29：Linux 5.11.8 只有 ACC_PRODUCT_CONFIG_PATH，
// 缺佐证标记（当时为 MUTUALLY_EXCLUSIVE_ENV_GROUPS，现为
// productConfigPathEnv）。跨档位时 doctor 仍应阻断，
// 但原因要说单壳切换静默回落，并指向双向账号转发，
// 不能只报"找不到标记"。
func TestMechanismCheckCrossVariantMissingCorroboratingToken(t *testing.T) {
	hits := map[string]bool{"ACC_PRODUCT_CONFIG_PATH": true}
	c := mechanismCheck(hits, "app.asar", true)
	if c.Level != Fail {
		t.Fatalf("跨档位应为 Fail, 实际 %v: %s", c.Level, c.Detail)
	}
	if !strings.Contains(c.Detail, "单壳切换会静默回落") {
		t.Errorf("应说明静默回落, 实际: %s", c.Detail)
	}
	if !strings.Contains(c.Hint, "国内客户端注入国际账号模型") ||
		!strings.Contains(c.Hint, "国际客户端注入国内账号模型") {
		t.Errorf("提示应包含双向账号转发, 实际: %s", c.Hint)
	}
}

// 标记齐备也不能给单壳切换放行：Windows 实测标记在、照样回落。
func TestMechanismCheckCrossVariantAllTokensStillFails(t *testing.T) {
	hits := map[string]bool{
		"ACC_PRODUCT_CONFIG_PATH": true,
		"productConfigPathEnv":    true,
	}
	if c := mechanismCheck(hits, "app.asar", true); c.Level != Fail {
		t.Errorf("跨档位标记齐备仍应 Fail, 实际 %v: %s", c.Level, c.Detail)
	}
}

// 同档位启动只缺佐证标记时降为警告，不阻断。
func TestMechanismCheckSameVariantMissingCorroboratingTokenWarns(t *testing.T) {
	hits := map[string]bool{"ACC_PRODUCT_CONFIG_PATH": true}
	if c := mechanismCheck(hits, "app.asar", false); c.Level != Warn {
		t.Errorf("同档位缺佐证标记应 Warn, 实际 %v: %s", c.Level, c.Detail)
	}
}

func TestMechanismCheckMissingEntryTokenFails(t *testing.T) {
	if c := mechanismCheck(map[string]bool{}, "app.asar", false); c.Level != Fail {
		t.Errorf("覆盖入口缺失应 Fail, 实际 %v", c.Level)
	}
}

func TestMechanismCheckSameVariantAllTokensOK(t *testing.T) {
	hits := map[string]bool{
		"ACC_PRODUCT_CONFIG_PATH": true,
		"productConfigPathEnv":    true,
	}
	if c := mechanismCheck(hits, "app.asar", false); c.Level != OK {
		t.Errorf("同档位标记齐备应 OK, 实际 %v: %s", c.Level, c.Detail)
	}
}
