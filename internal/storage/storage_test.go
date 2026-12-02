package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// mkFile 写一个文件并设定 mtime。
func mkFile(t *testing.T, path string, size int, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func TestIsBuildArtifact(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{`C:\s\modify_backup\18.d.eaf.pdb`, true},
		{`C:\s\modify_backup\18.d.HmuControl.exe`, false}, // .exe 不算：可能是交付物
		{`C:\repo\target\debug\app.rlib`, true},           // 路径段即可判定
		{`C:\repo\obj\foo.bin`, true},
		{`C:\repo\src\main.go`, false},
		{`C:\repo\docs\a.md`, false},
	}
	for _, c := range cases {
		if got := IsBuildArtifact(c.path); got != c.want {
			t.Errorf("IsBuildArtifact(%q)=%v，期望 %v", c.path, got, c.want)
		}
	}
}

// TestScanCountsBackupsAndEmptySessions 钉住两类判据：
// 备份按"路径段 + 年龄/产物"算可回收；空会话按"整目录小 + 久未动"算。
func TestScanCountsBackupsAndEmptySessions(t *testing.T) {
	root := t.TempDir()
	sess := filepath.Join(root, "workspace", "sessions")

	// 会话 A：有新有旧，外加一个构建产物（新，但 BuildArtifacts 时应可回收）
	a := filepath.Join(sess, "aaaa")
	mkFile(t, filepath.Join(a, "modify_backup", "old.go"), 1000, 20*24*time.Hour)
	mkFile(t, filepath.Join(a, "modify_backup", "new.go"), 500, time.Hour)
	mkFile(t, filepath.Join(a, "modify_backup", "x.pdb"), 800, time.Hour)
	mkFile(t, filepath.Join(a, "notes.txt"), 100, time.Hour)

	// 会话 B：空壳（小 + 旧）
	b := filepath.Join(sess, "bbbb")
	mkFile(t, filepath.Join(b, "center.backup.lock"), 10, 10*24*time.Hour)
	old := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(b, old, old); err != nil {
		t.Fatal(err)
	}

	mkFile(t, filepath.Join(root, "logs", "old.log"), 2000, 20*24*time.Hour)
	mkFile(t, filepath.Join(root, "logs", "new.log"), 300, time.Hour)
	mkFile(t, filepath.Join(root, "traces", "t.json"), 400, 20*24*time.Hour)

	rep, err := Scan(root, Options{Days: 14})
	if err != nil {
		t.Fatal(err)
	}
	by := map[Kind]Category{}
	for _, c := range rep.Categories {
		by[c.Key] = c
	}

	// 备份：三条都在，总大小 1000+500+800；可回收 = 旧的那条（1000）
	if got := by[KindBackups].Bytes; got != 2300 {
		t.Errorf("备份总字节 = %d，期望 2300", got)
	}
	if got := by[KindBackups].ReclaimableBytes; got != 1000 {
		t.Errorf("备份可回收 = %d，期望 1000（只有 20 天前那条）", got)
	}
	if rep.SessionsTotal != 2 || rep.SessionsEmpty != 1 {
		t.Errorf("会话统计 = 总 %d / 空 %d，期望 1 / 2", rep.SessionsTotal, rep.SessionsEmpty)
	}
	if got := by[KindEmptySessions].Bytes; got != 10 {
		t.Errorf("空会话字节 = %d，期望 10", got)
	}
	// 日志：旧的 2000 可回收；追踪：400 可回收
	if got := by[KindLogs].ReclaimableBytes; got != 2000 {
		t.Errorf("日志可回收 = %d，期望 2000", got)
	}
	if got := by[KindTraces].ReclaimableBytes; got != 400 {
		t.Errorf("追踪可回收 = %d，期望 400", got)
	}

	// 打开 BuildArtifacts 后，那条新的 .pdb 也算可回收
	rep2, err := Scan(root, Options{Days: 14, BuildArtifacts: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rep2.Categories {
		if c.Key == KindBackups && c.ReclaimableBytes != 1800 {
			t.Errorf("开启产物清理后可回收 = %d，期望 1800", c.ReclaimableBytes)
		}
	}
}

// TestPlanPruneAndExecute 钉住：预演与执行同一份计划；trash 可注入；
// 单条失败不影响其余，且错误逐条上报。
func TestPlanPruneAndExecute(t *testing.T) {
	root := t.TempDir()
	old := 30 * 24 * time.Hour
	mkFile(t, filepath.Join(root, "logs", "a.log"), 100, old)
	mkFile(t, filepath.Join(root, "logs", "b.log"), 100, old)
	mkFile(t, filepath.Join(root, "logs", "keep.log"), 100, time.Hour)

	plan, err := PlanPrune(root, []Kind{KindLogs}, Options{Days: 14})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Files != 2 {
		t.Fatalf("计划里应有 2 个文件，得到 %d", plan.Files)
	}

	var seen []string
	res := Execute(plan, func(p string) error {
		if filepath.Base(p) == "b.log" {
			return os.ErrPermission // 模拟被占用
		}
		seen = append(seen, filepath.Base(p))
		return nil
	})
	if res.Trashed != 1 || res.Failed != 1 {
		t.Errorf("结果 = 成功 %d / 失败 %d，期望 1/1", res.Trashed, res.Failed)
	}
	if len(res.Errors) != 1 || len(seen) != 1 {
		t.Errorf("错误应逐条上报，得到 %v / %v", res.Errors, seen)
	}

	// 未知类别必须报错，不能静默忽略
	if _, err := PlanPrune(root, []Kind{"nope"}, Options{}); err == nil {
		t.Error("未知类别应当报错")
	}
}

// TestAddBuildExcludesKeepsUnknownFields 钉住两件事：
// 只补缺的规则；客户端自己加的字段与已有规则一个都不能丢。
func TestAddBuildExcludesKeepsUnknownFields(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "workspace", "sessions", "sid-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := map[string]any{
		"excludedBackupRoots": []any{`C:\Users\x\.cache`, `**/node_modules/**`},
		"futureField":         map[string]any{"keep": true},
	}
	buf, _ := json.Marshal(orig)
	path := filepath.Join(dir, excludeFile)
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}

	res := AddBuildExcludes(root, 30)
	if res.Added != len(BuildExcludes) {
		t.Errorf("应补齐 %d 条，实际 %d", len(BuildExcludes), res.Added)
	}

	doc, roots, err := readExcludeRoots(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{`C:\Users\x\.cache`, `**/node_modules/**`} {
		found := false
		for _, r := range roots {
			if r == must {
				found = true
			}
		}
		if !found {
			t.Errorf("原有规则 %q 被弄丢了", must)
		}
	}
	if _, ok := doc["futureField"]; !ok {
		t.Error("未知字段 futureField 被抹掉了")
	}

	// 再跑一次不应该重复添加
	res2 := AddBuildExcludes(root, 30)
	if res2.Added != 0 {
		t.Errorf("第二次不应再添加，实际 %d", res2.Added)
	}

	// 撤销只删我们加的，原有两条要留着
	rm := RemoveBuildExcludes(root, 30)
	if rm.Removed != len(BuildExcludes) {
		t.Errorf("应撤销 %d 条，实际 %d", len(BuildExcludes), rm.Removed)
	}
	_, roots, _ = readExcludeRoots(path)
	if len(roots) != 2 {
		t.Errorf("撤销后应只剩原有 2 条，得到 %d 条：%v", len(roots), roots)
	}
}
