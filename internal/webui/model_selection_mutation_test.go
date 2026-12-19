package webui

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestModelSelectionRejectsAmbiguousMutation(t *testing.T) {
	for _, side := range []variant.ID{variant.CN, variant.Intl} {
		t.Run(string(side), func(t *testing.T) {
			env := newTestEnv(t, Options{})
			app := env.srv
			networkLookups := 0
			app.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
				networkLookups++
				return map[string]*usage.LiveAccount{"cn": {OK: true, Models: []usage.LiveModel{{ID: "previous"}}}, "intl": {OK: true, Models: []usage.LiveModel{{ID: "previous"}}}}
			}
			before := config.Config{SelectedCNModels: []string{"previous"}, SelectedIntlModels: []string{"previous"}}
			conf, err := config.Path()
			if err != nil {
				t.Fatal(err)
			}
			reqPath := "/api/custom-models/" + string(side) + "-selection"
			target := variant.Intl
			if side == variant.Intl {
				target = variant.CN
			}
			manifest := filepath.Join(app.probe().DataDir(target), "models.json")
			fixture := []byte(`{"models":[{"id":"wbmux-cn-previous"},{"id":"wbmux-intl-previous"},{"id":"user-model"}]}`)
			if err := os.MkdirAll(filepath.Dir(manifest), 0700); err != nil {
				t.Fatal(err)
			}
			invalid := []string{
				"", `{}`, `null`, `[]`, `{}{}`, `{"selected":null}`,
				`{"selected":[null]}`, `{"selected":{}}`, `{"selected":"previous"}`,
				`{"selected":[1]}`, `{"selected":[" "]}`, `{"action":"bad"}`,
				`{"model":"m"}`, `{"action":null,"model":"m"}`, `{"action":"","model":"m"}`,
				`{"action":"toggle"}`, `{"action":"toggle","model":" "}`,
				`{"action":"remove","model":null}`, `{"action":"add","model":3}`,
				`{"action":"oops","model":"m"}`, `{"action":"remove","model":"m","selected":[]}`,
				`{"action":"reset","selected":[]}`, `{"action":"all","model":""}`,
				`{"action":"all","selected":null}`, `{"selected":[],"model":""}`,
				`{"selected":[],"action":""}`, `{"selected":[],"unknown":true}`,
				`{"selected":["previous"],"selected":[]}`,
			}
			if side == variant.Intl {
				invalid = append(invalid, `{"action":"all"}`, `{"action":"reset"}`)
			}
			for i, body := range invalid {
				t.Run(fmt.Sprint(i), func(t *testing.T) {
					if err := config.Save(before); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(manifest, fixture, 0600); err != nil {
						t.Fatal(err)
					}
					configBefore, err := os.ReadFile(conf)
					if err != nil {
						t.Fatal(err)
					}
					networkLookups = 0
					res := env.do(t, "POST", reqPath, body, true)
					configAfter, err := os.ReadFile(conf)
					if err != nil {
						t.Fatal(err)
					}
					fileAfter, err := os.ReadFile(manifest)
					if err != nil {
						t.Fatal(err)
					}
					if res.code != 400 || networkLookups != 0 || !bytes.Equal(configBefore, configAfter) || !bytes.Equal(fixture, fileAfter) {
						t.Errorf("invalid body %q: HTTP=%d lookups=%d settingsChanged=%t manifestChanged=%t", body, res.code, networkLookups, !bytes.Equal(configBefore, configAfter), !bytes.Equal(fixture, fileAfter))
					}
				})
			}
			if res := env.do(t, "POST", reqPath, `{"selected":[]}`, true); res.code != 200 {
				t.Fatalf("explicit empty selection failed: %d %s", res.code, res.body)
			}
			cfg, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			if side == variant.CN && (cfg.SelectedCNModels == nil || len(cfg.SelectedCNModels) != 0) {
				t.Fatal("explicit empty CN selection lost")
			}
			if side == variant.Intl && len(cfg.SelectedIntlModels) != 0 {
				t.Fatal("explicit clear did not clear intl selection")
			}
		})
	}
}
