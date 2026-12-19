package usage

import (
	"github.com/HMuSeaB/wbmux/internal/variant"
	"io"
	"net/http"
	"testing"
)

func TestManualImportRequiresServerBoundUID(t *testing.T) {
	tests := []struct{ name, input, response, want string }{
		{"no-proof", "another-user", `{"models":[]}`, ""},
		{"unparseable", "another-user", `{`, ""},
		{"wrong-user", "another-user", `{"account":{"uid":"owner"}}`, ""},
		{"conflicting-server-identity", "", `{"account":{"uid":"owner"},"user":{"uid":"other"}}`, ""},
		{"matching", "owner", `{"account":{"uid":"owner"},"user":{"uid":"owner"}}`, "owner"},
		{"confirmed-no-input", "", `{"user":{"uid":"owner"}}`, "owner"},
	}
	for _, c := range tests {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			res, err := validateAndProbeToken(variant.CN, "fixture-opaque", c.input, func(endpoint, path, method, token, headerUID string, body io.Reader, headers map[string]string) ([]byte, error) {
				calls++
				if path != "/v3/config" || method != http.MethodGet || token != "fixture-opaque" || headerUID != "" {
					t.Fatal("manual UID sent as authentication evidence")
				}
				return []byte(c.response), nil
			})
			if calls != 1 {
				t.Fatal("validation not attempted exactly once")
			}
			if c.want == "" {
				if res != nil || err == nil {
					t.Fatal("unproven import accepted")
				}
				return
			}
			if err != nil || res == nil || res.UID != c.want {
				t.Fatalf("UID was not independently verified: %v", err)
			}
		})
	}
}
