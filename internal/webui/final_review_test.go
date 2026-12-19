package webui

import (
	"encoding/json"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFinalStaleProviderNeverFallsBack(t *testing.T) {
	env := newTestEnv(t, Options{})
	s := env.srv
	var provider, official atomic.Int32
	makeMock := func(name string, counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counter.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+name {
				t.Error("wrong identity")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"model\":\"fixture\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		}))
	}
	providerSrv := makeMock("fixture-provider", &provider)
	defer providerSrv.Close()
	officialSrv := makeMock("fixture-official", &official)
	defer officialSrv.Close()
	s.upstreamBaseFn = func() string { return officialSrv.URL }
	s.domesticEndpointFn = func() string { t.Error("unexpected CN route"); return officialSrv.URL }
	s.intlCredFn = func(*variant.Probe) (usage.ProxyCredentials, error) {
		return usage.ProxyCredentials{Token: "fixture-official", UID: "official-account"}, nil
	}
	if e := config.Save(config.Config{Providers: []config.Provider{{ID: "present", Name: "test", BaseURL: providerSrv.URL, APIKey: "fixture-provider", Models: []string{"allowed"}}}}); e != nil {
		t.Fatal(e)
	}
	for _, model := range []string{"wbmux-byok-deleted-alpha", "custom-local:wbmux-byok-deleted-alpha", "custom-local:custom-local:WBMuX-BYOK-DELETED-alpha", "wbmux-byok-present-removed", "wbmux-byok-present-", "custom-local:unmanaged"} {
		rec := chatViaHandler(t, s, model)
		if rec.Code != 404 {
			t.Errorf("%q got %d", model, rec.Code)
		}
	}
	if official.Load() != 0 || provider.Load() != 0 {
		t.Fatal("stale routing sent upstream")
	}
	if got := chatViaHandler(t, s, "custom-local:wbmux-byok-present-allowed"); got.Code != 200 {
		t.Fatal(got.Body.String())
	}
	if got := chatViaHandler(t, s, "official-model"); got.Code != 200 {
		t.Fatal(got.Body.String())
	}
	if official.Load() != 1 || provider.Load() != 1 {
		t.Fatalf("control routing failed: official %d, provider %d", official.Load(), provider.Load())
	}
}

func TestFinalReverseSourcesReconcileDuringOutage(t *testing.T) {
	env := newTestEnv(t, Options{})
	s := env.srv
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{"cn": {OK: true, Stale: true, Err: "fixture metadata offline", Models: []usage.LiveModel{{ID: "unseen"}}}}
	}
	p := filepath.Join(s.probe().DataDir(variant.Intl), "models.json")
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	raw := `{"futureField":"preserve","models":[{"id":"wbmux-cn-retained"},{"id":"wbmux-cn-unselected"},{"id":"wbmux-byok-old-old"},{"id":"wbmux-intl-other-source"},{"id":"user-model"}]}`
	if e := os.WriteFile(p, []byte(raw), 0600); e != nil {
		t.Fatal(e)
	}
	cfg := config.Config{SelectedCNModels: []string{"retained", "unseen"}, Providers: []config.Provider{{ID: "new", Name: "new", BaseURL: "http://127.0.0.1:1/v1", APIKey: "fixture", Models: []string{"fresh"}}}}
	if e := config.Save(cfg); e != nil {
		t.Fatal(e)
	}
	res := env.do(t, "POST", "/api/client/inject-cn-into-intl", "", true)
	if res.code != 500 || !strings.Contains(string(res.body), "fixture metadata offline") {
		t.Fatalf("partial status=%d %s", res.code, res.body)
	}
	var counts struct{ Added int }
	res.decode(t, &counts)
	if counts.Added != 1 {
		t.Fatalf("available source not synced: %s", res.body)
	}
	check := func(want, deleted []string) {
		t.Helper()
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		var entries struct {
			FutureField string
			Models      []struct{ ID string }
		}
		if e = json.Unmarshal(b, &entries); e != nil || entries.FutureField != "preserve" {
			t.Fatal("metadata lost")
		}
		ids := map[string]bool{}
		for _, m := range entries.Models {
			ids[m.ID] = true
		}
		for _, m := range want {
			if !ids[m] {
				t.Errorf("lost model %s", m)
			}
		}
		for _, m := range deleted {
			if ids[m] {
				t.Errorf("unexpected model %s", m)
			}
		}
	}
	check([]string{"wbmux-cn-retained", "wbmux-byok-new-fresh", "wbmux-intl-other-source", "user-model"}, []string{"wbmux-cn-unselected", "wbmux-cn-unseen", "wbmux-byok-old-old"})
	r := env.do(t, "POST", "/api/custom-models/cn-selection", `{"selected":[]}`, true)
	if r.code != 200 {
		t.Fatalf("explicit clear failed: %d %s", r.code, r.body)
	}
	now, e := config.Load()
	if e != nil || now.SelectedCNModels == nil || len(now.SelectedCNModels) != 0 {
		t.Fatal("explicit clear turned into default curated")
	}
	check([]string{"wbmux-byok-new-fresh", "wbmux-intl-other-source", "user-model"}, []string{"wbmux-cn-retained", "wbmux-cn-unseen", "wbmux-byok-old-old"})
}
