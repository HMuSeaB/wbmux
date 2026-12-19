package usage

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestProbeFreeModelSuccess(t *testing.T) {
	config.SetRoot(t.TempDir())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/chat/completions" {
			t.Errorf("请求路径不对: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok-free" {
			t.Errorf("Authorization 不对: %q", got)
		}
		if got := r.Header.Get("X-User-Id"); got != "uid-free" {
			t.Errorf("X-User-Id 不对: %q", got)
		}
		if r.Header.Get("X-Conversation-ID") == "" || r.Header.Get("X-Trace-ID") == "" {
			t.Errorf("缺少身份头: %v", r.Header)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"free-served\",\"choices\":[{\"delta\":{\"content\":\"收到\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"credit\":0}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer ts.Close()

	res := ProbeFreeModel(ts.URL, variant.Intl, credential.Credential{Token: "tok-free", UID: "uid-free"}, "free-model")
	if !res.OK {
		t.Fatalf("探测应成功，得到错误: %s", res.Err)
	}
	if res.Served != "free-served" {
		t.Errorf("应回显服务端模型 free-served，得到 %q", res.Served)
	}
	if res.Reply != "收到" {
		t.Errorf("回复应为 收到，得到 %q", res.Reply)
	}
	if res.PromptTokens != 5 || res.CompletionTokens != 2 || res.Credit != 0 {
		t.Errorf("tokens/积分解析不对: %+v", res)
	}
	if res.LatencyMs < 0 {
		t.Errorf("耗时不应为负: %d", res.LatencyMs)
	}
}

func TestProbeFreeModelHTTPError(t *testing.T) {
	config.SetRoot(t.TempDir())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":14003,"msg":"model busy"}`, http.StatusTooManyRequests)
	}))
	defer ts.Close()

	res := ProbeFreeModel(ts.URL, variant.Intl, credential.Credential{Token: "tok", UID: "uid"}, "free-x")
	if res.OK {
		t.Fatalf("上游 429 不应判成功: %+v", res)
	}
	if !strings.Contains(res.Err, "429") {
		t.Errorf("错误应包含状态码 429，得到 %q", res.Err)
	}
}

func TestProbeFreeModelEmptyToken(t *testing.T) {
	res := ProbeFreeModel("http://127.0.0.1:1", variant.CN, credential.Credential{}, "free-x")
	if res.OK || res.Err == "" {
		t.Fatalf("空令牌应直接失败: %+v", res)
	}
}
