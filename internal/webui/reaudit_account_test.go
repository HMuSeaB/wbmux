package webui

import (
	"bytes"
	"encoding/json"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
	"os"
	"path/filepath"
	"testing"
)

func TestReauditStrictAccountWrites(t *testing.T) {
	env := newTestEnv(t, Options{})
	type route struct{ path, body string }
	cases := []route{
		{"/api/accounts/switch", `{"side":"cn","id":"x","unexpected":1}`},
		{"/api/accounts/delete", `{"side":"cn","id":"x"} {}`},
		{"/api/accounts/delete", `{"side":"cn","id":null}`},
		{"/api/accounts/refresh", `{"side":"intl","id":"active"}`},
		{"/api/accounts/switch", `{"id":"x","id":"y","side":"cn"}`},
		{"/api/accounts/delete", `{"side":"cn","ID":"y","id":"x"}`},
		{"/api/accounts/model-selection", `{"side":"cn","id":"x","selected":[null]}`},
		{"/api/accounts/model-selection", `{"id":"x","selected":[]}`},
		{"/api/accounts/model-selection", `{"side":"cn","id":"x","selected":[],"model":"m"}`},
		{"/api/accounts/model-selection", `{"side":"cn","id":"x","model":"m","action":"typo"}`},
		{"/api/auth/start", `{"side":"cn","activate":null}`},
		{"/api/auth/start", `{}`},
		{"/api/credentials/import", `{"token":"fixture"}`},
		{"/api/credentials/import", `{"side":"cn","token":"fixture","bad":1}`},
	}
	for _, p := range []string{"/api/accounts/switch", "/api/accounts/delete", "/api/accounts/refresh", "/api/accounts/model-selection", "/api/auth/start", "/api/credentials/import"} {
		for _, j := range []string{"", "null", "[]", "{}{}", `{"side":"cn"}junk`} {
			cases = append(cases, route{p, j})
		}
	}
	for _, x := range cases {
		if r := env.do(t, "POST", x.path, x.body, true); r.code != 400 {
			t.Errorf("%s %s: %d", x.path, x.body, r.code)
		}
	}
}

func TestReauditDeleteScopeAndPartial(t *testing.T) {
	for _, mode := range []string{"unknown", "success", "models-broken", "settings-broken"} {
		t.Run(mode, func(t *testing.T) {
			env := newTestEnv(t, Options{})
			p := env.srv.probe()
			for i, id := range []string{"a-b", "a"} {
				saveTestAccount(t, p, variant.CN, credential.Account{ID: id, UID: "uid-" + id, Token: "fixture"}, i == 0)
			}
			cp, err := config.Path()
			if err != nil {
				t.Fatal(err)
			}
			cfg := []byte(`{"futureSetting":{"keep":"yes"},"accountModelSelections":{"cn:a":["m"],"cn:a-b":["m"]}}`)
			mpath := filepath.Join(p.DataDir(variant.CN), "models.json")
			models := []byte(`{"future":{"k":true},"models":[{"id":"wbmux-acct-cn-a-m"},{"id":"wbmux-acct-cn-a-b-m"},{"id":"wbmux-acct-intl-a-m"},{"id":"user-model"}]}`)
			if mode == "models-broken" {
				models = []byte("{broken")
			}
			if mode == "settings-broken" {
				cfg = []byte("{broken")
			}
			if err = os.MkdirAll(filepath.Dir(mpath), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(mpath, models, 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(cp, cfg, 0600); err != nil {
				t.Fatal(err)
			}
			vp := filepath.Join(filepath.Dir(cp), "accounts_cn.json")
			before, err := os.ReadFile(vp)
			if err != nil {
				t.Fatal(err)
			}
			id := "a"
			if mode == "unknown" {
				id = "absent"
			}
			res := env.do(t, "POST", "/api/accounts/delete", `{"side":"cn","id":"`+id+`"}`, true)
			after, err := os.ReadFile(vp)
			if err != nil {
				t.Fatal(err)
			}
			mf, err := os.ReadFile(mpath)
			if err != nil {
				t.Fatal(err)
			}
			cf, err := os.ReadFile(cp)
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				OK, Deleted bool
				Error       string
			}
			res.decode(t, &out)
			if mode == "unknown" {
				if res.code != 404 || out.OK || out.Deleted || !bytes.Equal(before, after) || !bytes.Equal(mf, models) || !bytes.Equal(cf, cfg) {
					t.Fatalf("unknown delete wrote or succeeded: %d %s", res.code, res.body)
				}
				return
			}
			if !out.Deleted {
				t.Fatalf("missing committed deletion: %s", res.body)
			}
			remaining, e := credential.ListAccounts(nil, variant.CN)
			if e != nil || len(remaining) != 1 || remaining[0].ID != "a-b" || !remaining[0].Active {
				t.Fatalf("bad surviving identity: %v", e)
			}
			if mode == "success" {
				if res.code != 200 || !out.OK {
					t.Fatalf("expected success %d %s", res.code, res.body)
				}
			} else if res.code != 500 || out.OK || out.Error == "" {
				t.Fatalf("missing partial failure: %d %s", res.code, res.body)
			}
			if mode == "models-broken" {
				if !bytes.Equal(mf, models) {
					t.Fatal("corrupt models overwritten")
				}
			} else {
				if bytes.Contains(mf, []byte(`"wbmux-acct-cn-a-m"`)) {
					t.Fatal("stale deleted model")
				}
				for _, k := range []string{"wbmux-acct-cn-a-b-m", "wbmux-acct-intl-a-m", "user-model", "future"} {
					if !bytes.Contains(mf, []byte(k)) {
						t.Fatalf("unrelated model data removed: %s", k)
					}
				}
			}
			if mode == "settings-broken" {
				if !bytes.Equal(cf, cfg) {
					t.Fatal("invalid settings overwritten")
				}
			} else {
				var c struct {
					Future     map[string]string   `json:"futureSetting"`
					Selections map[string][]string `json:"accountModelSelections"`
				}
				if json.Unmarshal(cf, &c) != nil || c.Future["keep"] != "yes" || len(c.Selections) != 1 || len(c.Selections["cn:a-b"]) != 1 {
					t.Fatalf("unrelated setting changed: %s", cf)
				}
			}
		})
	}
}

func TestReauditSavedSelectionFailedSync(t *testing.T) {
	env := newTestEnv(t, Options{})
	p := env.srv.probe()
	saveTestAccount(t, p, variant.CN, credential.Account{ID: "a", UID: "uid", Token: "fixture"}, true)
	path := filepath.Join(p.DataDir(variant.CN), "models.json")
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte("{broken"), 0600); e != nil {
		t.Fatal(e)
	}
	env.srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount { return map[string]*usage.LiveAccount{} }
	env.srv.accountLiveFn = func(variant.ID, credential.Account, bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{{ID: "fixture"}}}, nil
	}
	res := env.do(t, "POST", "/api/accounts/model-selection", `{"side":"cn","id":"a","selected":["fixture"]}`, true)
	var result struct{ OK, Saved bool }
	res.decode(t, &result)
	if res.code != 500 || result.OK || !result.Saved {
		t.Fatalf("status=%d body=%s", res.code, res.body)
	}
	cfg, e := config.Load()
	if e != nil || len(cfg.AccountModelSelections["cn:a"]) != 1 {
		t.Fatalf("selection not saved: %v", e)
	}
	body, e := os.ReadFile(path)
	if e != nil || string(body) != "{broken" {
		t.Fatal("damaged file was overwritten")
	}
}
