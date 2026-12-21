package usage

import (
	"os"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// 联调用例：验证每个国际版账号都能真实拉到模型清单与积分包。
//
//	WBMUX_LIVE_PROBE=1 go test ./internal/usage/ -run LiveFetchAccountLive -v
//
// 2026-12-21 之前这里经常失败成"拉模型清单失败：HTTP 404"：其实是
// /v3/config 偶发 429 限流，再被早已下线的 /v2/enterprises/personal/models
// 回退盖成了 404。现在 /v3/config 会重试、国际侧不再走那条死回退。
func TestLiveFetchAccountLiveIntl(t *testing.T) {
	if os.Getenv("WBMUX_LIVE_PROBE") != "1" {
		t.Skip("联调用例：设 WBMUX_LIVE_PROBE=1 才跑")
	}
	p := variant.DefaultProbe()
	accs, err := credential.ListAccounts(p, variant.Intl)
	if err != nil {
		t.Fatalf("ListAccounts(intl): %v", err)
	}
	if len(accs) == 0 {
		t.Skip("本机没有国际版账号池")
	}
	for _, acc := range accs {
		name := acc.Nickname
		if name == "" {
			name = acc.ID
		}
		live, err := FetchAccountLive(variant.Intl, credential.CredentialOfAccount(acc))
		if err != nil {
			t.Fatalf("FetchAccountLive(%s): %v", name, err)
		}
		if live == nil || !live.OK {
			t.Fatalf("FetchAccountLive(%s) 未成功: %+v", name, live)
		}
		t.Logf("国际账号 %s：模型 %d 个，积分包 %d 个", name, len(live.Models), len(live.Packages))
	}
}
