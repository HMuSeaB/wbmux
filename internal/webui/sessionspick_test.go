package webui

import "testing"

// 清理已勾选 / 交接提示词两个接口的参数校验测试。
//
// 真正动库行的路径需要客户端 sqlite 运行时（测试环境里没有），由
// internal/sessions 的单元测试与实机验证覆盖；这里钉住 HTTP 层的护栏：
// 方法、令牌、必填参数。

func TestPickCleanRejectsWrongMethod(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, "GET", "/api/sessions/clean/pick", "", true)
	if res.code != 405 {
		t.Fatalf("该 405，实际 %d：%s", res.code, res.body)
	}
}

func TestPickCleanRequiresToken(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, "POST", "/api/sessions/clean/pick", `{"ids":["x"]}`, false)
	if res.code != 403 {
		t.Fatalf("无令牌该 403，实际 %d", res.code)
	}
}

func TestPickCleanRequiresIDs(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, "POST", "/api/sessions/clean/pick", `{"ids":[]}`, true)
	if res.code != 400 {
		t.Fatalf("空 ids 该 400，实际 %d：%s", res.code, res.body)
	}
}

func TestHandoffRequiresID(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, "POST", "/api/sessions/handoff", `{}`, true)
	if res.code != 400 {
		t.Fatalf("缺 id 该 400，实际 %d：%s", res.code, res.body)
	}
}

func TestHandoffRejectsWrongMethod(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, "GET", "/api/sessions/handoff?id=x", "", true)
	if res.code != 405 {
		t.Fatalf("该 405，实际 %d", res.code)
	}
}

func TestEmbedHandoffsEmptyList(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, "GET", "/api/embed/handoffs", "", true)
	if res.code != 200 {
		t.Fatalf("该 200，实际 %d：%s", res.code, res.body)
	}
	var got struct {
		Items []struct {
			File string `json:"file"`
		} `json:"items"`
	}
	res.decode(t, &got)
	if len(got.Items) != 0 {
		t.Fatalf("空目录该返回空列表，实际 %+v", got.Items)
	}
}

func TestEmbedCurrentNotDetected(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, "GET", "/api/embed/current", "", true)
	if res.code != 200 {
		t.Fatalf("该 200，实际 %d：%s", res.code, res.body)
	}
	var got struct {
		Detected bool `json:"detected"`
	}
	res.decode(t, &got)
	if got.Detected {
		t.Fatal("测试环境没有 WB 会话，不该识别出当前对话")
	}
}

func TestEmbedHandoffRejectsBadFile(t *testing.T) {
	env := newTestEnv(t, Options{})
	for _, f := range []string{"config.json", "handoff_../x.md", "handoff_/x.md"} {
		res := env.do(t, "GET", "/api/embed/handoff?file="+f, "", true)
		if res.code != 400 {
			t.Errorf("非法文件名 %q 该 400，实际 %d", f, res.code)
		}
	}
}

func TestEmbedHandoffDeleteRejectsBadFile(t *testing.T) {
	env := newTestEnv(t, Options{})
	for _, f := range []string{"", "config.json", "handoff_../x.md", "handoff_/x.md"} {
		res := env.do(t, "POST", "/api/embed/handoff/delete", `{"file":"`+f+`"}`, true)
		if res.code != 400 {
			t.Errorf("非法文件名 %q 该 400，实际 %d：%s", f, res.code, res.body)
		}
	}
	res := env.do(t, "GET", "/api/embed/handoff/delete", "", true)
	if res.code != 405 {
		t.Fatalf("该 405，实际 %d", res.code)
	}
}

func TestEmbedHandoffCleanEmptyDir(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, "POST", "/api/embed/handoff/clean", `{"keep":5}`, true)
	if res.code != 200 {
		t.Fatalf("该 200，实际 %d：%s", res.code, res.body)
	}
	var got struct {
		Removed int `json:"removed"`
	}
	res.decode(t, &got)
	if got.Removed != 0 {
		t.Fatalf("空目录不该删任何文件，实际 removed=%d", got.Removed)
	}
}
