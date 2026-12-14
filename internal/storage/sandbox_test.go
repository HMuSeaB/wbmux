package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// dayDir 造一天的天目录，返回目录名。
func dayDir(t *testing.T, root string, daysAgo int) string {
	t.Helper()
	day := time.Now().AddDate(0, 0, -daysAgo).Format("20060102")
	if err := os.MkdirAll(filepath.Join(root, "logs", "sandbox", day), 0o755); err != nil {
		t.Fatalf("建目录 %s: %v", day, err)
	}
	return day
}

func mkSandboxFile(t *testing.T, root, day, name string, size int) string {
	t.Helper()
	p := filepath.Join(root, "logs", "sandbox", day, name)
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatalf("写 %s: %v", p, err)
	}
	return p
}

// TestScanSandboxByDay 校验：今天不动、够旧的整天可回收、非日期目录被忽略。
func TestScanSandboxByDay(t *testing.T) {
	root := t.TempDir()
	today := dayDir(t, root, 0)
	mkSandboxFile(t, root, today, "sandbox_center_1_000.log", 3000)

	fresh := dayDir(t, root, 3) // 3 天前：保留期(7)内
	mkSandboxFile(t, root, fresh, "sandbox_center_2_000.log", 1000)

	old := dayDir(t, root, 10) // 10 天前：超过保留期
	mkSandboxFile(t, root, old, "sandbox_center_3_000.log", 2000)
	mkSandboxFile(t, root, old, "sandbox_center_3_001.log", 500)

	// dumps 不是日期目录，必须原样忽略，不能出现在可回收里
	if err := os.MkdirAll(filepath.Join(root, "logs", "sandbox", "dumps"), 0o755); err != nil {
		t.Fatal(err)
	}
	mkSandboxFile(t, root, "dumps", "x.bin", 9999)

	rep := ScanSandbox(root, SandboxRetentionDays)
	if rep.TotalBytes != 3000+1000+2000+500+9999 {
		t.Fatalf("总量 = %d，期望 %d", rep.TotalBytes, 3000+1000+2000+500+9999)
	}
	if rep.ReclaimableBytes != 2500 {
		t.Fatalf("可回收 = %d，期望 2500", rep.ReclaimableBytes)
	}
	if rep.BiggestBytes != 9999 {
		t.Fatalf("最大单文件 = %d，期望 9999", rep.BiggestBytes)
	}

	byDay := map[string]SandboxDay{}
	for _, d := range rep.Days {
		byDay[d.Day] = d
	}
	if len(byDay) != 4 {
		t.Fatalf("识别到 %d 个目录，期望 4（3 个日期目录 + dumps）", len(byDay))
	}
	if !byDay[today].InUse || byDay[today].Reclaimable {
		t.Fatalf("今天应当 InUse 且不可回收：%+v", byDay[today])
	}
	if byDay[fresh].Reclaimable {
		t.Fatalf("3 天前不该可回收：%+v", byDay[fresh])
	}
	if !byDay[old].Reclaimable || byDay[old].Files != 2 {
		t.Fatalf("10 天前应当可回收且 2 个文件：%+v", byDay[old])
	}
	// 非日期目录照实计入总量，但永远不可回收——看不懂的东西不动。
	if dumps, ok := byDay["dumps"]; !ok || dumps.Reclaimable || !dumps.InUse {
		t.Fatalf("dumps 应当计入且不可回收：%+v", dumps)
	}
}

// TestPlanSandboxPruneNeverTouchesToday 校验计划里绝不出现今天。
func TestPlanSandboxPruneNeverTouchesToday(t *testing.T) {
	root := t.TempDir()
	today := dayDir(t, root, 0)
	mkSandboxFile(t, root, today, "a.log", 100)
	old := dayDir(t, root, 30)
	mkSandboxFile(t, root, old, "b.log", 100)

	plan, err := PlanSandboxPrune(root, SandboxRetentionDays)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 1 {
		t.Fatalf("计划 %d 条，期望 1 条", len(plan.Items))
	}
	it := plan.Items[0]
	if !it.Dir || it.Kind != KindSandboxLogs {
		t.Fatalf("应当是整目录的 sandboxLogs 条目：%+v", it)
	}
	if it.Path == filepath.Join(root, "logs", "sandbox", today) {
		t.Fatal("计划里混进了今天，必须拦下")
	}
}

// TestPlanPruneLogsSkipsSandbox 校验日志类不会顺手带走 sandbox（包括 All 模式）。
func TestPlanPruneLogsSkipsSandbox(t *testing.T) {
	root := t.TempDir()
	today := dayDir(t, root, 0)
	oldSandboxFile := mkSandboxFile(t, root, today, "live.log", 100)
	oldLog := filepath.Join(root, "logs", "cli.log")
	if err := os.WriteFile(oldLog, make([]byte, 50), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().AddDate(0, 0, -30)
	if err := os.Chtimes(oldLog, past, past); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanPrune(root, []Kind{KindLogs}, Options{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 1 || plan.Items[0].Path != oldLog {
		t.Fatalf("日志计划应当只含 cli.log，实际 %+v", plan.Items)
	}
	if plan.Items[0].Path == oldSandboxFile {
		t.Fatal("sandbox 文件被日志类带走了")
	}
}

// TestScanCountsSandboxOnce 校验 audit 里 sandbox 不被重复计入日志类。
func TestScanCountsSandboxOnce(t *testing.T) {
	root := t.TempDir()
	today := dayDir(t, root, 0)
	mkSandboxFile(t, root, today, "live.log", 400)
	if err := os.WriteFile(filepath.Join(root, "logs", "cli.log"), make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := Scan(root, Options{Days: 14})
	if err != nil {
		t.Fatal(err)
	}
	by := map[Kind]Category{}
	for _, c := range rep.Categories {
		by[c.Key] = c
	}
	if by[KindLogs].Bytes != 100 {
		t.Fatalf("运行日志 = %d，期望只算 cli.log 的 100", by[KindLogs].Bytes)
	}
	if by[KindSandboxLogs].Bytes != 400 {
		t.Fatalf("沙箱日志 = %d，期望 400", by[KindSandboxLogs].Bytes)
	}
	if by[KindSandboxLogs].ReclaimableBytes != 0 {
		t.Fatalf("今天的沙箱日志不该可回收，实际 %d", by[KindSandboxLogs].ReclaimableBytes)
	}
}
