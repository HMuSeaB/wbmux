package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/storage"
)

// seedSandboxTree 造 logs/sandbox 的天目录：今天 + 30 天前。
// 今天那一天必须永远留在盘上——客户端的沙箱中心正持有句柄往里写。
func seedSandboxTree(t *testing.T) (root, today, old string) {
	t.Helper()
	root = t.TempDir()
	now := time.Now()
	today = now.Format("20060102")
	old = now.AddDate(0, 0, -30).Format("20060102")
	for day, size := range map[string]int{today: 4000, old: 3000} {
		dir := filepath.Join(root, "logs", "sandbox", day)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sandbox_center_1_000.log"), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, today, old
}

func TestStorageSandboxReportsDays(t *testing.T) {
	root, today, old := seedSandboxTree(t)
	s := newStorageTestServer(t, root)

	rec := httptest.NewRecorder()
	s.handleStorageSandbox(rec, httptest.NewRequest(http.MethodGet, "/api/storage/sandbox", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d，body=%s", rec.Code, rec.Body.String())
	}
	var rep storage.SandboxReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if rep.RetainDays != storage.SandboxRetentionDays {
		t.Errorf("保留期 = %d，期望 %d", rep.RetainDays, storage.SandboxRetentionDays)
	}
	if rep.TotalBytes != 7000 {
		t.Errorf("总量 = %d，期望 7000", rep.TotalBytes)
	}
	if rep.ReclaimableBytes != 3000 {
		t.Errorf("可回收 = %d，期望 3000（只有 30 天前那天）", rep.ReclaimableBytes)
	}
	byDay := map[string]storage.SandboxDay{}
	for _, d := range rep.Days {
		byDay[d.Day] = d
	}
	if !byDay[today].InUse || byDay[today].Reclaimable {
		t.Errorf("今天必须是在用且不可回收：%+v", byDay[today])
	}
	if !byDay[old].Reclaimable {
		t.Errorf("30 天前必须可回收：%+v", byDay[old])
	}
}

func TestStorageSandboxPruneDryRunThenExecute(t *testing.T) {
	root, today, old := seedSandboxTree(t)
	s := newStorageTestServer(t, root)

	// 1) 预演：只回计划，不动盘
	rec := httptest.NewRecorder()
	s.handleStorageSandboxPrune(rec, httptest.NewRequest(http.MethodGet, "/api/storage/sandbox/prune", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("预演状态码 %d，body=%s", rec.Code, rec.Body.String())
	}
	var pre struct {
		Executed bool         `json:"executed"`
		Mode     string       `json:"mode"`
		Plan     storage.Plan `json:"plan"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pre); err != nil {
		t.Fatalf("预演响应不是合法 JSON: %v", err)
	}
	if pre.Executed {
		t.Error("预演不该标记为已执行")
	}
	if pre.Mode != "permanent" {
		t.Errorf("默认模式 = %q，期望 permanent", pre.Mode)
	}
	if len(pre.Plan.Items) != 1 {
		t.Fatalf("计划 %d 条，期望 1 条", len(pre.Plan.Items))
	}
	if _, err := os.Stat(filepath.Join(root, "logs", "sandbox", old)); err != nil {
		t.Fatalf("预演就把目录删了：%v", err)
	}

	// 2) 执行：旧天目录消失，今天原样
	body := bytes.NewBufferString(`{"dryRun":false,"confirm":true}`)
	rec = httptest.NewRecorder()
	s.handleStorageSandboxPrune(rec, httptest.NewRequest(http.MethodPost, "/api/storage/sandbox/prune", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("执行状态码 %d，body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Executed bool           `json:"executed"`
		Result   storage.Result `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("执行响应不是合法 JSON: %v", err)
	}
	if !out.Executed || out.Result.Trashed != 1 {
		t.Fatalf("应当删掉 1 个天目录：%+v", out)
	}
	if _, err := os.Stat(filepath.Join(root, "logs", "sandbox", old)); !os.IsNotExist(err) {
		t.Fatal("旧天目录没删掉")
	}
	if _, err := os.Stat(filepath.Join(root, "logs", "sandbox", today)); err != nil {
		t.Fatalf("今天的目录被误删：%v", err)
	}
}

// TestIndexPageCarriesSandboxSection 保证打包出来的单页里真的有这一段。
// 资源是 go:embed 的，改了 assets 忘了重建会静默少一块，只有断言能拦住。
func TestIndexPageCarriesSandboxSection(t *testing.T) {
	page, err := RenderIndexPage()
	if err != nil {
		t.Fatalf("渲染单页失败: %v", err)
	}
	text := string(page)
	for _, want := range []string{"命令审计日志", "btn-sandbox-prune", "sandbox-body"} {
		if !bytes.Contains([]byte(text), []byte(want)) {
			t.Errorf("单页里缺少 %q", want)
		}
	}
}

// TestStorageSandboxPruneNeedsConfirm：没 confirm 就只能拿预演。
func TestStorageSandboxPruneNeedsConfirm(t *testing.T) {
	root, _, old := seedSandboxTree(t)
	s := newStorageTestServer(t, root)

	body := bytes.NewBufferString(`{"dryRun":false,"confirm":false}`)
	rec := httptest.NewRecorder()
	s.handleStorageSandboxPrune(rec, httptest.NewRequest(http.MethodPost, "/api/storage/sandbox/prune", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d，body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Executed bool `json:"executed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if out.Executed {
		t.Fatal("没有 confirm 却执行了")
	}
	if _, err := os.Stat(filepath.Join(root, "logs", "sandbox", old)); err != nil {
		t.Fatalf("没确认却删了目录：%v", err)
	}
}
