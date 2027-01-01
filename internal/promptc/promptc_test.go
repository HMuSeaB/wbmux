package promptc

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func writeRunFile(t *testing.T, dir string, body string) string {
	t.Helper()
	p := filepath.Join(dir, "run.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLookupMissingFileReturnsEmpty(t *testing.T) {
	if got := lookupAt(filepath.Join(t.TempDir(), "nope.json")); got != "" {
		t.Fatalf("缺文件应返回空串，得到 %q", got)
	}
}

func TestLookupBrokenJSONReturnsEmpty(t *testing.T) {
	p := writeRunFile(t, t.TempDir(), "{not json")
	if got := lookupAt(p); got != "" {
		t.Fatalf("坏 JSON 应返回空串，得到 %q", got)
	}
}

func TestLookupRejectsNonLoopback(t *testing.T) {
	p := writeRunFile(t, t.TempDir(), `{"url":"http://10.0.0.8:1234/ui/atelier?t=abc","origin":"http://10.0.0.8:1234","token":"abc"}`)
	if got := lookupAt(p); got != "" {
		t.Fatalf("非回环地址应被拒绝，得到 %q", got)
	}
}

func TestLookupHealthyServer(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Promptc-Token") != "tok123" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"name":"promptc"}`))
	}))
	defer ts.Close()

	url := ts.URL + "/ui/atelier?t=tok123"
	orig := runFile
	runFile = func() (string, error) {
		return writeRunFile(t, t.TempDir(), fmt.Sprintf(`{"url":%q,"origin":%q,"token":"tok123","pid":1}`, url, ts.URL)), nil
	}
	defer func() { runFile = orig }()

	if got := Lookup(); got != url {
		t.Fatalf("健康服务应返回 URL %q，得到 %q", url, got)
	}
}

func TestLookupWrongTokenRejected(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer ts.Close()

	p := writeRunFile(t, t.TempDir(), fmt.Sprintf(`{"url":%q,"origin":%q,"token":"bad"}`, ts.URL+"/ui/atelier?t=bad", ts.URL))
	if got := lookupAt(p); got != "" {
		t.Fatalf("探活 403 应返回空串，得到 %q", got)
	}
}

func TestLookupWrongServiceNameRejected(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 端口被别的服务复用：返回 200 但不是 promptc。
		_, _ = w.Write([]byte(`{"ok":true,"name":"other"}`))
	}))
	defer ts.Close()

	p := writeRunFile(t, t.TempDir(), fmt.Sprintf(`{"url":%q,"origin":%q,"token":"t"}`, ts.URL+"/ui/atelier?t=t", ts.URL))
	if got := lookupAt(p); got != "" {
		t.Fatalf("非 promptc 服务应返回空串，得到 %q", got)
	}
}

func TestLookupDeadServerReturnsEmpty(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := ts.URL
	ts.Close()

	p := writeRunFile(t, t.TempDir(), fmt.Sprintf(`{"url":%q,"origin":%q,"token":"t"}`, url+"/ui/atelier?t=t", url))
	if got := lookupAt(p); got != "" {
		t.Fatalf("已关闭的服务应返回空串，得到 %q", got)
	}
}

// 防止 json import 被误删：info 的字段名与 promptc 写入的 run.json 一致。
func TestInfoFieldsMatchRunFile(t *testing.T) {
	raw := `{"url":"http://127.0.0.1:1/ui/atelier?t=x","origin":"http://127.0.0.1:1","port":1,"token":"x","pid":42,"repoRoot":"/r","startedAt":"2026-12-30T00:00:00.000Z"}`
	var in info
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	if in.URL == "" || in.Origin == "" || in.Token == "" || in.PID != 42 {
		t.Fatalf("run.json 字段解析不完整: %+v", in)
	}
}
