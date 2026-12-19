package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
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
	"time"
)

func TestFollowupMixedSourcesRetainAuthorizedOnly(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	exp := time.Now().Add(time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{ID: "acct", UID: "owner", Token: "fixture", ExpiresAt: exp}, true)
	online := false
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		if online {
			return map[string]*usage.LiveAccount{"intl": {OK: true, Models: []usage.LiveModel{{ID: "never-seen"}}}}
		}
		return map[string]*usage.LiveAccount{"intl": {OK: true, Stale: true, Models: []usage.LiveModel{{ID: "never-seen"}}, Err: "offline"}}
	}
	srv.accountLiveFn = func(variant.ID, credential.Account, bool) (*usage.LiveAccount, error) {
		return nil, fmt.Errorf("offline account metadata")
	}
	cfg := config.Config{
		SelectedIntlModels:     []string{"still-checked", "never-seen"},
		AccountModelSelections: map[string][]string{"cn:acct": {"keep", "unseen"}, "intl:missing": {"keep"}},
		Providers:              []config.Provider{{ID: "fixture", Name: "Test", BaseURL: "http://127.0.0.1:1/v1", APIKey: "fake", Models: []string{"new"}}},
	}
	if e := config.Save(cfg); e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(p.DataDir(variant.CN), "models.json")
	if e := os.MkdirAll(filepath.Dir(file), 0700); e != nil {
		t.Fatal(e)
	}
	raw := `{"future":"keep","models":[{"id":"wbmux-intl-still-checked","name":"original"},{"id":"wbmux-intl-cleared"},{"id":"wbmux-acct-cn-acct-keep"},{"id":"wbmux-acct-cn-acct-cleared"},{"id":"wbmux-acct-intl-missing-keep"},{"id":"wbmux-byok-stale-a"},{"id":"user-model"}]}`
	if e := os.WriteFile(file, []byte(raw), 0600); e != nil {
		t.Fatal(e)
	}
	verify := func(add int, want, not []string) {
		t.Helper()
		count, _, e := srv.syncInto()
		if e != nil || count != add {
			t.Fatalf("writes=%d: %v", count, e)
		}
		b, e := os.ReadFile(file)
		if e != nil {
			t.Fatal(e)
		}
		var m struct {
			Future string
			Models []map[string]any
		}
		if json.Unmarshal(b, &m) != nil || m.Future != "keep" {
			t.Fatal("unrelated manifest data changed")
		}
		ids := map[string]bool{}
		for _, v := range m.Models {
			id, _ := v["id"].(string)
			ids[id] = true
			if id == "wbmux-intl-still-checked" && v["name"] != "original" {
				t.Fatal("lost original model data")
			}
		}
		for _, id := range want {
			if !ids[id] {
				t.Errorf("selected/authorized entry lost: %s", id)
			}
		}
		for _, id := range not {
			if ids[id] {
				t.Errorf("unapproved or unsupported entry surfaced: %s", id)
			}
		}
	}
	verify(1, []string{"wbmux-intl-still-checked", "wbmux-acct-cn-acct-keep", "wbmux-byok-fixture-new", "user-model"}, []string{"wbmux-intl-cleared", "wbmux-intl-never-seen", "wbmux-acct-cn-acct-cleared", "wbmux-acct-cn-acct-unseen", "wbmux-acct-intl-missing-keep", "wbmux-byok-stale-a"})
	online = true
	verify(2, []string{"wbmux-intl-never-seen", "wbmux-acct-cn-acct-keep", "user-model"}, []string{"wbmux-intl-still-checked"})
	online = false
	cfg = config.Config{}
	if e := config.Save(cfg); e != nil {
		t.Fatal(e)
	}
	verify(0, []string{"user-model"}, []string{"wbmux-intl-never-seen", "wbmux-acct-cn-acct-keep", "wbmux-byok-fixture-new"})
}

func TestFollowupRetryReportsFinalAttempt(t *testing.T) {
	for _, scenario := range []string{"402", "429", "413", "401", "disconnect"} {
		t.Run(scenario, func(t *testing.T) {
			env := newTestEnv(t, Options{})
			s := env.srv
			exp := time.Now().Add(time.Hour).UnixMilli()
			for i, id := range []string{"target", "spare"} {
				saveTestAccount(t, s.probe(), variant.Intl, credential.Account{ID: id, UID: id, Token: "initial-" + id, ExpiresAt: exp}, i == 0)
			}
			if e := config.Save(config.Config{AccountModelSelections: map[string][]string{"intl:target": {"alpha"}, "intl:spare": {"alpha"}}}); e != nil {
				t.Fatal(e)
			}
			var requests, refreshes atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				if n == 1 {
					if r.Header.Get("Authorization") != "Bearer initial-target" {
						t.Error("first identity changed")
					}
					w.WriteHeader(401)
					_, _ = io.WriteString(w, `{"error":{"message":"initial-auth-failure"}}`)
					return
				}
				if n != 2 || r.Header.Get("Authorization") != "Bearer fresh-target" || r.Header.Get("X-User-Id") != "target" {
					t.Error("retried with wrong identity or sent again")
				}
				if scenario == "disconnect" {
					conn, _, e := w.(http.Hijacker).Hijack()
					if e != nil {
						t.Error(e)
						return
					}
					_ = conn.Close()
					return
				}
				var status int
				_, _ = fmt.Sscan(scenario, &status)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":{"message":"actual-retry-result"}}`)
			}))
			defer upstream.Close()
			s.upstreamBaseFn = func() string { return upstream.URL }
			s.chatRefreshAccountFn = func(_ context.Context, _ *http.Client, _ *variant.Probe, side variant.ID, id string) (*credential.Account, error) {
				refreshes.Add(1)
				if side != variant.Intl || id != "target" {
					t.Error("wrong refresh identity")
				}
				return &credential.Account{ID: id, Side: string(side), UID: "target", Token: "fresh-target"}, nil
			}
			rec := chatViaHandler(t, s, "wbmux-acct-intl-target-alpha")
			status, want := 502, "EOF"
			if scenario != "disconnect" {
				_, _ = fmt.Sscan(scenario, &status)
				want = "actual-retry-result"
			}
			if rec.Code != status || !strings.Contains(rec.Body.String(), want) || strings.Contains(rec.Body.String(), "initial-auth-failure") || requests.Load() != 2 || refreshes.Load() != 1 {
				t.Fatalf("status=%d response=%s requests=%d refreshes=%d", rec.Code, rec.Body, requests.Load(), refreshes.Load())
			}
		})
	}
}

func TestFollowupCNSelectionReportsPartial(t *testing.T) {
	env := newTestEnv(t, Options{})
	s := env.srv
	online := true
	s.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{"cn": {OK: online, Models: []usage.LiveModel{{ID: "alpha"}}}}
	}
	file := filepath.Join(s.probe().DataDir(variant.Intl), "models.json")
	if e := os.MkdirAll(filepath.Dir(file), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(file, []byte("{broken"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, mode := range []string{"all", "reset"} {
		res := env.do(t, "POST", "/api/custom-models/cn-selection", `{"action":"`+mode+`"}`, true)
		var out struct {
			Ok, Saved bool
			Selected  []string
			Error     string
		}
		res.decode(t, &out)
		if res.code != 500 || out.Ok || !out.Saved || out.Error == "" {
			t.Fatalf("%s: %d %s", mode, res.code, res.body)
		}
		cfg, e := config.Load()
		if e != nil {
			t.Fatal(e)
		}
		if mode == "all" && len(cfg.SelectedCNModels) != 1 {
			t.Fatal("all not saved")
		}
		if mode == "reset" && len(cfg.SelectedCNModels) != 0 {
			t.Fatal("reset not saved")
		}
	}
	online = false
	if e := config.Save(config.Config{SelectedCNModels: []string{"keep"}}); e != nil {
		t.Fatal(e)
	}
	res := env.do(t, "POST", "/api/custom-models/cn-selection", `{"action":"all"}`, true)
	if res.code != 503 {
		t.Fatalf("offline all returned %d", res.code)
	}
	cfg, e := config.Load()
	if e != nil || len(cfg.SelectedCNModels) != 1 || cfg.SelectedCNModels[0] != "keep" {
		t.Fatal("offline all changed settings")
	}
	b, e := os.ReadFile(file)
	if e != nil || string(b) != "{broken" {
		t.Fatal("failed sync overwrote manifest")
	}
}
