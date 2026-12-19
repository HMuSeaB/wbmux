package webui

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestAccountsProbeFreeNeverSends(t *testing.T) {
	env := newTestEnv(t, Options{})
	var calls atomic.Int32
	env.srv.freeProbeFn = func(string, variant.ID, credential.Credential, string) usage.FreeModelProbeResult {
		calls.Add(1)
		return usage.FreeModelProbeResult{}
	}
	env.srv.accountLiveFn = func(variant.ID, credential.Account, bool) (*usage.LiveAccount, error) {
		calls.Add(1)
		return nil, errors.New("unexpected")
	}
	for _, body := range []string{"", "{}", `{"side":"cn"}`, `{"side":"intl","refresh":true}`} {
		if res := env.do(t, "POST", "/api/accounts/probe-free", body, true); res.code != 403 {
			t.Fatalf("body=%q: %d", body, res.code)
		}
	}
	if res := env.do(t, "POST", "/api/probe", "{}", true); res.code != 403 {
		t.Fatalf("legacy live probe: %d", res.code)
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected upstream lookups or sends: %d", calls.Load())
	}
}
