package webui

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDataJobsAPI(t *testing.T) {
	env := newTestEnv(t, Options{})

	// 没有令牌 → 403
	if resp := env.do(t, http.MethodGet, "/api/data/jobs", "", false); resp.code != http.StatusForbidden {
		t.Fatalf("无令牌应 403，得到 %d: %s", resp.code, resp.body)
	}

	// 空列表 + 默认数据库路径
	resp := env.do(t, http.MethodGet, "/api/data/jobs", "", true)
	if resp.code != http.StatusOK {
		t.Fatalf("GET /api/data/jobs = %d: %s", resp.code, resp.body)
	}
	var list struct {
		Jobs      []dataJobView `json:"jobs"`
		DefaultDB string        `json:"defaultDb"`
	}
	resp.decode(t, &list)
	if len(list.Jobs) != 0 || !strings.HasSuffix(filepath.ToSlash(list.DefaultDB), "/data/dashboard.db") {
		t.Fatalf("初始列表异常: %+v", list)
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "销售.csv")
	if err := os.WriteFile(src, []byte("订单号,金额\nA001,12.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"source":          src,
		"table":           "sales",
		"keyColumns":      []string{"订单号"},
		"intervalMinutes": 0, // 手动任务：测试里不让后台调度真的触发
	})
	resp = env.do(t, http.MethodPost, "/api/data/jobs", string(body), true)
	if resp.code != http.StatusOK {
		t.Fatalf("新增任务失败 %d: %s", resp.code, resp.body)
	}
	var created struct {
		Job dataJobView `json:"job"`
	}
	resp.decode(t, &created)
	if created.Job.ID == "" || created.Job.Table != "sales" || !created.Job.Enabled {
		t.Fatalf("新增返回异常: %+v", created.Job)
	}
	if !strings.HasSuffix(filepath.ToSlash(created.Job.ResolvedDB), "/data/dashboard.db") {
		t.Errorf("默认 DB 路径异常: %q", created.Job.ResolvedDB)
	}
	jobID := created.Job.ID

	// 非法新增：缺少 source / 主键列不存在 → 400
	for _, bad := range []string{`{"source":""}`, `{"source":` + mustJSON(t, src) + `,"keyColumns":["不存在"]}`} {
		if r := env.do(t, http.MethodPost, "/api/data/jobs", bad, true); r.code != http.StatusBadRequest {
			t.Errorf("非法请求 %s 应 400，得到 %d: %s", bad, r.code, r.body)
		}
	}

	// 列表里能看到
	resp = env.do(t, http.MethodGet, "/api/data/jobs", "", true)
	resp.decode(t, &list)
	if len(list.Jobs) != 1 || list.Jobs[0].ID != jobID {
		t.Fatalf("列表应包含新任务: %+v", list)
	}

	// 修改启用状态
	resp = env.do(t, http.MethodPost, "/api/data/jobs/update", `{"id":"`+jobID+`","enabled":false}`, true)
	if resp.code != http.StatusOK {
		t.Fatalf("停用失败 %d: %s", resp.code, resp.body)
	}
	var upd struct {
		Job dataJobView `json:"job"`
	}
	resp.decode(t, &upd)
	if upd.Job.Enabled {
		t.Errorf("应已停用: %+v", upd.Job)
	}
	if r := env.do(t, http.MethodPost, "/api/data/jobs/update", `{"id":"`+jobID+`","intervalMinutes":-1}`, true); r.code != http.StatusBadRequest {
		t.Errorf("负间隔应 400，得到 %d", r.code)
	}
	if r := env.do(t, http.MethodPost, "/api/data/jobs/update", `{"id":"nope","enabled":true}`, true); r.code != http.StatusNotFound {
		t.Errorf("未知任务应 404，得到 %d", r.code)
	}

	// 同步参数校验
	if r := env.do(t, http.MethodPost, "/api/data/sync", `{}`, true); r.code != http.StatusBadRequest {
		t.Errorf("缺 id 应 400，得到 %d", r.code)
	}
	if r := env.do(t, http.MethodPost, "/api/data/sync", `{"id":"nope"}`, true); r.code != http.StatusNotFound {
		t.Errorf("未知任务同步应 404，得到 %d", r.code)
	}

	// 删除
	if r := env.do(t, http.MethodPost, "/api/data/jobs/remove", `{"id":"nope"}`, true); r.code != http.StatusNotFound {
		t.Errorf("删除未知任务应 404，得到 %d", r.code)
	}
	resp = env.do(t, http.MethodPost, "/api/data/jobs/remove", `{"id":"`+jobID+`"}`, true)
	if resp.code != http.StatusOK {
		t.Fatalf("删除失败 %d: %s", resp.code, resp.body)
	}
	resp = env.do(t, http.MethodGet, "/api/data/jobs", "", true)
	resp.decode(t, &list)
	if len(list.Jobs) != 0 {
		t.Fatalf("删除后列表应为空: %+v", list.Jobs)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
