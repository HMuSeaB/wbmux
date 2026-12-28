package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/storage"
)

// newStorageTestServer 造一个数据目录指向临时树的 Server。
// 与其它测试一样：绝不扫真实的 ~/.workbuddy。
func newStorageTestServer(t *testing.T, root string) *Server {
	t.Helper()
	s := newQuotaTestServer(t)
	s.dataDirFn = func() string { return root }
	return s
}

func seedStorageTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	old := 30 * 24 * time.Hour
	write := func(rel string, size int, age time.Duration) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join("workspace", "sessions", "sid", "modify_backup", "a.pdb"), 4096, time.Hour)
	write(filepath.Join("logs", "old.log"), 2048, old)
	write(filepath.Join("logs", "new.log"), 100, time.Hour)
	return root
}

func TestStorageAuditReportsCategories(t *testing.T) {
	root := seedStorageTree(t)
	s := newStorageTestServer(t, root)

	rec := httptest.NewRecorder()
	s.handleStorageAudit(rec, httptest.NewRequest(http.MethodGet, "/api/storage/audit", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d，body=%s", rec.Code, rec.Body.String())
	}
	var rep storage.Report
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if rep.Root != root {
		t.Errorf("root = %q，期望 %q", rep.Root, root)
	}
	var logs *storage.Category
	for i := range rep.Categories {
		if rep.Categories[i].Key == storage.KindLogs {
			logs = &rep.Categories[i]
		}
	}
	if logs == nil || logs.ReclaimableBytes != 2048 {
		t.Errorf("日志可回收应为 2048，得到 %+v", logs)
	}
}

// TestStoragePruneNeedsBothFlags 钉住"两道确认"：
// 只有 dryRun=false 且 confirm=true 才真的动文件。
func TestStoragePruneNeedsBothFlags(t *testing.T) {
	root := seedStorageTree(t)
	s := newStorageTestServer(t, root)
	oldLog := filepath.Join(root, "logs", "old.log")

	post := func(body string) map[string]any {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/storage/prune", strings.NewReader(body))
		s.handleStoragePrune(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("状态码 %d，body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("响应不是合法 JSON: %v", err)
		}
		return out
	}

	// 只给 dryRun=false：不执行
	out := post(`{"dryRun":false,"kinds":["logs"]}`)
	if out["executed"] != false {
		t.Fatalf("缺少 confirm 时不应执行，得到 %v", out["executed"])
	}
	if _, err := os.Stat(oldLog); err != nil {
		t.Fatal("预演阶段就动了文件")
	}

	// 两个都给：执行。测试环境没有真实回收站，MoveToTrash 会把文件删掉，
	// 这里只断言"接口认为执行了"且计划里有 1 个文件。
	out = post(`{"dryRun":false,"confirm":true,"kinds":["logs"]}`)
	if out["executed"] != true {
		t.Fatalf("两道确认齐备时应执行，得到 %v", out["executed"])
	}
	plan, _ := out["plan"].(map[string]any)
	if plan == nil || plan["files"].(float64) != 1 {
		t.Errorf("计划里应恰好 1 个文件，得到 %v", plan)
	}
}

// TestStorageExcludeNeedsConfirm 钉住排除规则也要确认，
// 且确认前只回将要写入的规则，不动任何文件。
func TestStorageExcludeNeedsConfirm(t *testing.T) {
	root := seedStorageTree(t)
	dir := filepath.Join(root, "workspace", "sessions", "sid")
	path := filepath.Join(dir, "excluded_backup_roots.json")
	if err := os.WriteFile(path, []byte(`{"excludedBackupRoots":["C:\\Users\\x\\.cache"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newStorageTestServer(t, root)

	post := func(body string) map[string]any {
		rec := httptest.NewRecorder()
		s.handleStorageExclude(rec, httptest.NewRequest(http.MethodPost, "/api/storage/exclude", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("状态码 %d，body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	out := post(`{"action":"add"}`)
	if out["executed"] != false {
		t.Error("未确认时不应写入")
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "*.pdb") {
		t.Fatal("未确认就改了排除清单")
	}

	out = post(`{"action":"add","confirm":true}`)
	if out["executed"] != true {
		t.Errorf("确认后应执行，得到 %v", out)
	}
	raw, _ = os.ReadFile(path)
	if !strings.Contains(string(raw), "**/*.pdb") {
		t.Error("确认后应写入构建产物规则")
	}
	if !strings.Contains(string(raw), `C:\\Users\\x\\.cache`) {
		t.Error("原有规则被弄丢了")
	}

	// 撤销
	post(`{"action":"remove","confirm":true}`)
	raw, _ = os.ReadFile(path)
	if strings.Contains(string(raw), "**/*.pdb") {
		t.Error("撤销后不应再有产物规则")
	}
}

// TestStoragePrunePermanentMode 确认勾选「永久删除」时走物理删除，
// 返回 mode=permanent，且不会碰范围外的文件。
func TestStoragePrunePermanentMode(t *testing.T) {
	root := seedStorageTree(t)
	s := newStorageTestServer(t, root)
	oldLog := filepath.Join(root, "logs", "old.log")
	newLog := filepath.Join(root, "logs", "new.log")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/storage/prune",
		strings.NewReader(`{"dryRun":false,"confirm":true,"kinds":["logs"],"permanent":true}`))
	s.handleStoragePrune(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d，body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if out["executed"] != true {
		t.Fatalf("应执行清理，得到 %v", out["executed"])
	}
	if out["mode"] != "permanent" {
		t.Errorf("mode = %v，期望 permanent", out["mode"])
	}
	if _, err := os.Stat(oldLog); !os.IsNotExist(err) {
		t.Errorf("旧日志应被永久删除，stat err=%v", err)
	}
	if _, err := os.Stat(newLog); err != nil {
		t.Errorf("范围外的新日志不应被动，stat err=%v", err)
	}
}
