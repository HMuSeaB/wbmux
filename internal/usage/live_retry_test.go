package usage

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

const testConfigBody = `{"code":0,"msg":"OK","data":{"models":[{"id":"m1","name":"Model One","credits":"1.00x"}]}}`

func TestLiveJSONRetries429ThenSucceeds(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&hits, 1)
		if n <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error_msg":"Too Many Requests"}`)
			return
		}
		_, _ = io.WriteString(w, testConfigBody)
	}))
	defer srv.Close()

	raw, err := liveJSON(srv.URL, "/v3/config", http.MethodGet, "tok", "uid", nil, nil)
	if err != nil {
		t.Fatalf("429 后重试应成功: %v", err)
	}
	if !strings.Contains(string(raw), `"m1"`) {
		t.Fatalf("回包数据不对: %s", raw)
	}
	if got := atomic.LoadInt32(&hits); got != 3 {
		t.Fatalf("应共尝试 3 次，实际 %d 次", got)
	}
}

func TestLiveJSONDoesNotRetry404(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error_msg":"404 Route Not Found"}`)
	}))
	defer srv.Close()

	_, err := liveJSON(srv.URL, "/v3/config", http.MethodGet, "tok", "uid", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("应报 HTTP 404，得到 %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("404 不是瞬时错误，不该重试，实际 %d 次", got)
	}
}

func TestLiveJSONDoesNotRetryPost(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error_msg":"Too Many Requests"}`)
	}))
	defer srv.Close()

	_, err := liveJSON(srv.URL, "/billing/meter/get-user-resource-summary", http.MethodPost, "tok", "uid", strings.NewReader("{}"), nil)
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("应报 429，得到 %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("写请求不该重试，实际 %d 次", got)
	}
}

// TestFetchLiveModelsIntlSkipsDeadFallback 钉住国际侧不再走已下线的
// /v2/enterprises/personal/models 回退：它固定 404，会把 /v3/config 的真实
// 错误（比如 429 限流）盖成一句"HTTP 404"。
func TestFetchLiveModelsIntlSkipsDeadFallback(t *testing.T) {
	var configHits, fallbackHits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/config":
			atomic.AddInt32(&configHits, 1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error_msg":"Too Many Requests"}`)
		case "/v2/enterprises/personal/models":
			atomic.AddInt32(&fallbackHits, 1)
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error_msg":"404 Route Not Found"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cred := credential.Credential{Token: "tok-intl", UID: "uid-intl"}
	_, _, err := fetchLiveModels(srv.URL, cred, variant.Intl)
	if err == nil {
		t.Fatal("应返回错误")
	}
	if !strings.Contains(err.Error(), "429") {
		t.Fatalf("错误应保留 /v3/config 的真实原因（429），得到 %v", err)
	}
	if strings.Contains(err.Error(), "404") {
		t.Fatalf("不该被已下线的回退路径盖成 404: %v", err)
	}
	if got := atomic.LoadInt32(&fallbackHits); got != 0 {
		t.Fatalf("国际侧不该再请求已下线的回退路由，实际 %d 次", got)
	}
	if got := atomic.LoadInt32(&configHits); got != liveJSONMaxAttempts {
		t.Fatalf("/v3/config 应重试到上限 %d 次，实际 %d 次", liveJSONMaxAttempts, got)
	}
}

func TestFetchLiveModelsCNStillFallsBack(t *testing.T) {
	var fallbackHits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/config":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error_msg":"not found"}`)
		case "/v2/enterprises/personal/models":
			atomic.AddInt32(&fallbackHits, 1)
			_, _ = io.WriteString(w, testConfigBody)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cred := credential.Credential{Token: "tok-cn", UID: "uid-cn"}
	models, _, err := fetchLiveModels(srv.URL, cred, variant.CN)
	if err != nil {
		t.Fatalf("国内侧应回退成功: %v", err)
	}
	if len(models) == 0 || models[0].ID != "m1" {
		t.Fatalf("回退结果不对: %+v", models)
	}
	if got := atomic.LoadInt32(&fallbackHits); got != 1 {
		t.Fatalf("国内侧应回退一次，实际 %d 次", got)
	}
}

func TestFetchLiveModelsSingleflight(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(120 * time.Millisecond)
		_, _ = io.WriteString(w, testConfigBody)
	}))
	defer srv.Close()

	cred := credential.Credential{Token: "tok-sf", UID: "uid-sf"}
	var wg sync.WaitGroup
	results := make([][]LiveModel, 6)
	errs := make([]error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], _, errs[i] = fetchLiveModels(srv.URL, cred, variant.Intl)
		}(i)
	}
	wg.Wait()

	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("同一令牌的并发调用应合并成一次上游请求，实际 %d 次", got)
	}
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("goroutine %d 出错: %v", i, errs[i])
		}
		if len(results[i]) != 1 || results[i][0].ID != "m1" {
			t.Fatalf("goroutine %d 结果不对: %+v", i, results[i])
		}
	}
}
