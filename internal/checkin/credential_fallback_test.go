package checkin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
	"github.com/HMuSeaB/wbmux/internal/variant/varianttest"
)

// TestIntlCredentialFallsBackToVaultWhenClientCredMissing 钉住国际版单账号入口的
// 兜底：国际账号的凭据存在 wbmux 自己的账号池（accounts_intl.json）里，机器上
// 没有国际版客户端凭据文件时（没装客户端、或客户端凭据被清），不能直接失败。
func TestIntlCredentialFallsBackToVaultWhenClientCredMissing(t *testing.T) {
	t.Cleanup(config.SetRoot(t.TempDir()))
	credential.ClearCache()
	// 空主目录：没有任何官方客户端凭据文件。
	probe := varianttest.Probe(t.TempDir())

	if _, err := credential.SaveAccount(nil, variant.Intl, credential.Account{
		ID:       "acc_intl",
		UID:      "uid-intl",
		Nickname: "国际号",
		Token:    "tok-intl-vault-0123456789",
		Domain:   "www.workbuddy.ai",
	}, true); err != nil {
		t.Fatalf("seed intl vault: %v", err)
	}

	authCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCh <- r.Header.Get("Authorization")
		_, _ = io.WriteString(w, intlCheckedInBody)
	}))
	t.Cleanup(srv.Close)

	d := Deps{Endpoint: srv.URL, Probe: probe}
	st, err := Query(d, variant.Intl)
	if err != nil {
		t.Fatalf("没有客户端凭据文件时应回退到账号池里的活跃国际账号: %v", err)
	}
	if !st.Active {
		t.Fatalf("回退后拿到的状态应有效: %+v", st)
	}
	if got := <-authCh; got != "Bearer tok-intl-vault-0123456789" {
		t.Fatalf("应使用账号池里活跃账号的 Token，得到 %q", got)
	}
}
