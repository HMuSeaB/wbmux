package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
	if want := len(ExcludePatterns(root)); res.Added != want {
		t.Errorf("应补齐 %d 条，实际 %d", want, res.Added)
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
	if want := len(ExcludePatterns(root)); rm.Removed != want {
		t.Errorf("应撤销 %d 条，实际 %d", want, rm.Removed)
	}
	_, roots, _ = readExcludeRoots(path)
	if len(roots) != 2 {
		t.Errorf("撤销后应只剩原有 2 条，得到 %d 条：%v", len(roots), roots)
	}
}

// TestPlanPruneCoalescesFullBackupDirs 钉住"整目录回收"这条优化：
//
// 逐文件移回收站在本机 30–50ms/个，一万七千个要十几分钟，用户会以为卡死。
// 所以当某个会话的 modify_backup 目录**全部**命中时，应当合并成一条目录项。
// 但只要有文件没到期，就必须退回逐文件——不能把没到期的备份一起带走。
func TestPlanPruneCoalescesFullBackupDirs(t *testing.T) {
	root := t.TempDir()
	old := 30 * 24 * time.Hour
	fresh := time.Hour

	// 会话 A：三条全老 → 应合并成一条目录项
	a := filepath.Join(root, "workspace", "sessions", "aaaa", "modify_backup")
	mkFile(t, filepath.Join(a, "x.go"), 100, old)
	mkFile(t, filepath.Join(a, "y.go"), 100, old)

	// 会话 B：一老一新 → 只能逐文件，且只挑老的那条
	b := filepath.Join(root, "workspace", "sessions", "bbbb", "modify_backup")
	mkFile(t, filepath.Join(b, "old.go"), 100, old)
	mkFile(t, filepath.Join(b, "new.go"), 100, fresh)

	plan, err := PlanPrune(root, []Kind{KindBackups}, Options{Days: 14})
	if err != nil {
		t.Fatal(err)
	}
	var dirItems, fileItems int
	for _, it := range plan.Items {
		if it.Dir {
			dirItems++
			if filepath.Base(it.Path) != "modify_backup" {
				t.Errorf("目录项应指向 modify_backup，得到 %s", it.Path)
			}
		} else {
			fileItems++
			if filepath.Base(it.Path) != "old.go" {
				t.Errorf("部分命中时只应挑老文件，得到 %s", it.Path)
			}
		}
	}
	if dirItems != 1 || fileItems != 1 {
		t.Errorf("期望 1 个目录项 + 1 个文件项，得到 %d + %d", dirItems, fileItems)
	}
	if plan.Files != 3 {
		t.Errorf("计划里应计 3 个文件（2 + 1），得到 %d", plan.Files)
	}
}

// TestExecuteBatchedFallsBackToSingle 钉住批处理的失败语义：
// 批调用失败时必须逐条重试，否则 failed 只是"有一批出事了"，用户不知道是谁。
func TestExecuteBatchedFallsBackToSingle(t *testing.T) {
	plan := Plan{Items: []Item{
		{Path: `C:/a/1.log`, Kind: KindLogs, Bytes: 10, Files: 1},
		{Path: `C:/a/2.log`, Kind: KindLogs, Bytes: 10, Files: 1},
		{Path: `C:/a/dir`, Kind: KindEmptySessions, Bytes: 10, Files: 1, Dir: true},
	}}

	var batched int
	res := ExecuteBatched(plan,
		func(paths []string) error { batched += len(paths); return os.ErrDeadlineExceeded },
		func(p string) error {
			if filepath.Base(p) == "2.log" {
				return os.ErrPermission
			}
			return nil
		}, 200)

	if batched != 2 {
		t.Errorf("两个文件应尝试一次批调用，实际累计 %d", batched)
	}
	if res.Trashed != 2 || res.Failed != 1 {
		t.Errorf("结果 = 成功 %d / 失败 %d，期望 2/1", res.Trashed, res.Failed)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "2.log") {
		t.Errorf("失败应定位到具体文件，得到 %v", res.Errors)
	}
}

// TestExcludePatternsCoverClientOwnData 钉住"别备份自己的备份"这条：
//
// 客户端默认就排除了 debug/statsig/plugins/binaries，却漏了 projects 与
// workspace——于是它在备份自己的对话正文，也在备份自己的备份目录。
// 2026-12-02 实测：单会话 2.1GB 备份里，.jsonl 副本占 378MB。
func TestExcludePatternsCoverClientOwnData(t *testing.T) {
	root := `C:/Users/x/.workbuddy`
	pats := ExcludePatterns(root)
	need := map[string]bool{
		filepath.Join(root, "projects"):  false,
		filepath.Join(root, "workspace"): false,
		filepath.Join(root, "logs"):      false,
		filepath.Join(root, "traces"):    false,
		"**/*.pdb":                       false,
		"**/target/**":                   false,
	}
	for _, p := range pats {
		if _, ok := need[p]; ok {
			need[p] = true
		}
	}
	for p, found := range need {
		if !found {
			t.Errorf("排除规则里缺少 %q", p)
		}
	}
}

// TestEnsureExclusionsRestoresAfterClientRewrite 钉住"被覆写后能补回来"：
//
// 客户端每次会话启动都用内置默认值重写 excluded_backup_roots.json，
// 我们追加的规则整份消失（2026-12-02 实测重启后 projects/workspace 就没了）。
// 守护进程靠 EnsureExclusions 补；但用户点过「撤销」时必须真的不补，
// 否则撤销按钮形同虚设。
func TestEnsureExclusionsRestoresAfterClientRewrite(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "workspace", "sessions", "sid-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, excludeFile)
	// 客户端写的默认清单：只有它自己的规则
	clientDefault := `{"excludedBackupRoots":["C://Users//x//.cache","**/node_modules/**"]}`
	if err := os.WriteFile(path, []byte(clientDefault), 0o600); err != nil {
		t.Fatal(err)
	}

	// 未启用：不补
	if n := EnsureExclusions(root, 30); n != 0 {
		t.Errorf("未启用时不应改动，实际补了 %d 个会话", n)
	}
	if raw, _ := os.ReadFile(path); string(raw) != clientDefault {
		t.Error("未启用却改了清单")
	}

	// 启用后：补齐
	if err := SetExclusionsEnabled(root, true); err != nil {
		t.Fatal(err)
	}
	if missing := MissingExclusions(root, 30); missing != 1 {
		t.Errorf("启用后应报告 1 个会话缺规则，得到 %d", missing)
	}
	if n := EnsureExclusions(root, 30); n != 1 {
		t.Errorf("应补 1 个会话，得到 %d", n)
	}
	if missing := MissingExclusions(root, 30); missing != 0 {
		t.Errorf("补完后不应再缺，得到 %d", missing)
	}

	// 撤销后：又不补
	if err := SetExclusionsEnabled(root, false); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(path, []byte(clientDefault), 0o600)
	if n := EnsureExclusions(root, 30); n != 0 {
		t.Errorf("撤销后不应再补，实际 %d", n)
	}
}

// TestAllModeIgnoresAge 钉住"全部"范围：
//
// 默认 14 天判据下，刚清过的机器会显示"占用 2.85GB、可回收 0 B"，
// 用户以为清不掉（2026-12-03 的反馈）。All=true 时年龄不再参与判断，
// 整个类别都算可回收——这是界面上"全部（不论年龄）"那条选项的后端语义。
func TestAllModeIgnoresAge(t *testing.T) {
	root := t.TempDir()
	fresh := time.Hour
	mkFile(t, filepath.Join(root, "logs", "a.log"), 500, fresh)
	mkFile(t, filepath.Join(root, "log-2", "x"), 0, fresh) // 无关文件，确认不会被扫进来
	mkFile(t, filepath.Join(root, "traces", "t.json"), 300, fresh)

	// 默认判据：都是新的，无可回收
	rep, err := Scan(root, Options{Days: 14})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rep.Categories {
		if c.Key == KindLogs && c.ReclaimableBytes != 0 {
			t.Errorf("14 天判据下新日志不该算可回收，得到 %d", c.ReclaimableBytes)
		}
	}

	// All：同一条日志变成可回收
	rep, err = Scan(root, Options{All: true})
	if err != nil {
		t.Fatal(err)
	}
	var logs Category
	for _, c := range rep.Categories {
		if c.Key == KindLogs {
			logs = c
		}
	}
	if logs.ReclaimableBytes != 500 {
		t.Errorf("All 模式下日志应全部可回收（500），得到 %d", logs.ReclaimableBytes)
	}
	if !rep.All {
		t.Error("报告里应标记 all=true，界面据此提示")
	}

	// 计划侧同样生效
	plan, err := PlanPrune(root, []Kind{KindLogs}, Options{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Files != 1 {
		t.Errorf("All 模式下应计划 1 个文件，得到 %d", plan.Files)
	}
}

// TestSessionsBreakdown 钉住"按会话拆三个分量"：
// 备份可清、索引只统计、其它不动。以及单会话清理只碰它自己。
func TestSessionsBreakdown(t *testing.T) {
	root := t.TempDir()
	old := 30 * 24 * time.Hour
	fresh := time.Hour

	mkFile(t, filepath.Join(root, "workspace", "sessions", "aaa", "modify_backup", "x.pdb"), 4000, fresh)
	mkFile(t, filepath.Join(root, "workspace", "sessions", "aaa", "modify_backup", "old.go"), 1000, old)
	mkFile(t, filepath.Join(root, "workspace", "sessions", "aaa", ".modify_backup_meta", "x.pdb"), 50, fresh)
	mkFile(t, filepath.Join(root, "workspace", "sessions", "bbb", "modify_backup", "y.go"), 500, old)

	list := Sessions(root, Options{Days: 14, BuildArtifacts: true})
	if len(list) != 2 {
		t.Fatalf("应有 2 个会话，得到 %d", len(list))
	}
	// 按总字节降序：aaa(5050) 在 bbb(500) 前
	a, b := list[0], list[1]
	if a.ID != "aaa" || b.ID != "bbb" {
		t.Fatalf("排序不对：%s, %s", a.ID, b.ID)
	}
	if a.Backup != 5000 || a.Meta != 50 || a.Bytes != 5050 {
		t.Errorf("aaa 拆分不对：backup=%d meta=%d bytes=%d", a.Backup, a.Meta, a.Bytes)
	}
	// 旧的 1000 + 产物 4000 都可回收；索引不算可回收
	if a.Reclaimable != 5000 {
		t.Errorf("aaa 可回收应为 5000，得到 %d", a.Reclaimable)
	}
	if b.Reclaimable != 500 {
		t.Errorf("bbb 可回收应为 500，得到 %d", b.Reclaimable)
	}

	// 单会话清理：只含 aaa 的备份
	plan, err := PlanSessionPrune(root, "aaa", Options{Days: 14, BuildArtifacts: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Files != 2 {
		t.Errorf("aaa 应计划 2 个文件，得到 %d", plan.Files)
	}
	for _, it := range plan.Items {
		if !strings.Contains(it.Path, "aaa") {
			t.Errorf("单会话计划里混进了别人的文件：%s", it.Path)
		}
	}
}

// TestNewKindsAndMultiSessionPrune 覆盖 2026-12-04 新增的两类：
// changes-detail / file-history 也是"历史记录"，删了只丢回看能力，
// 比备份的代价小；以及项目级清理（多会话）只清备份。
func TestNewKindsAndMultiSessionPrune(t *testing.T) {
	root := t.TempDir()
	old := 30 * 24 * time.Hour
	fresh := time.Hour

	mkFile(t, filepath.Join(root, "changes-detail", "s1", "cd_1.json"), 700, fresh)
	mkFile(t, filepath.Join(root, "file-history", "s1", "abc@v2"), 400, fresh)
	mkFile(t, filepath.Join(root, "workspace", "sessions", "s1", "modify_backup", "a.go"), 900, fresh)
	mkFile(t, filepath.Join(root, "workspace", "sessions", "s2", "modify_backup", "b.go"), 600, old)

	// 默认判据：都太新
	rep, err := Scan(root, Options{Days: 14})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rep.Categories {
		if (c.Key == KindChangesDetail || c.Key == KindFileHistory) && c.Bytes == 0 {
			t.Errorf("%s 应被统计到，得到 0 字节", c.Key)
		}
		if c.Key == KindChangesDetail && c.ReclaimableBytes != 0 {
			t.Error("新文件在 14 天判据下不该算可回收")
		}
	}

	// 全部范围：三类都可回收
	plan, err := PlanPrune(root, []Kind{KindChangesDetail, KindFileHistory}, Options{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Files != 2 {
		t.Errorf("两个新类别应计划 2 个文件，得到 %d", plan.Files)
	}

	// 项目级清理：两个会话，只含 s2（旧的）；All 时两个都在
	multi, err := PlanSessionsPrune(root, []string{"s1", "s2"}, Options{Days: 14})
	if err != nil {
		t.Fatal(err)
	}
	if multi.Files != 1 {
		t.Errorf("默认判据下应只计划 s2 的 1 个文件，得到 %d", multi.Files)
	}
	multiAll, err := PlanSessionsPrune(root, []string{"s1", "s2"}, Options{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if multiAll.Files != 2 || multiAll.Bytes != 1500 {
		t.Errorf("All 下应 2 个文件 / 1500 字节，得到 %d / %d", multiAll.Files, multiAll.Bytes)
	}
	for _, it := range multiAll.Items {
		if !strings.Contains(it.Path, "modify_backup") {
			t.Errorf("多会话计划只该动备份，出现 %s", it.Path)
		}
	}
}

// TestTranscriptHints 覆盖"库记录没了怎么显示标题"：
// 优先 ai-title，其次首条用户消息里第一行有内容的文字（跳过 system-reminder 块）。
func TestTranscriptHints(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "projects", "d-4rchive-Code-wbmux")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	withTitle := filepath.Join(dir, "aaaa.jsonl")
	body := `{"type":"session-meta","id":"x"}
{"type":"message","role":"user","content":[{"type":"input_text","text":"<system-reminder>\n上下文\n</system-reminder>\n审查一下这个 PR"}]}
{"type":"ai-title","aiTitle":"审查PR"}
`
	if err := os.WriteFile(withTitle, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	// 没有 ai-title：退回首条用户消息
	noTitle := filepath.Join(dir, "bbbb.jsonl")
	body2 := `{"type":"message","role":"user","content":[{"type":"input_text","text":"<system-reminder>\n噪声\n</system-reminder>\n帮我清一下回收站"}]}
`
	if err := os.WriteFile(noTitle, []byte(body2), 0o644); err != nil {
		t.Fatal(err)
	}

	hints := TranscriptHints(root, []string{"aaaa", "bbbb", "cccc"})
	if hints["aaaa"].Title != "审查PR" {
		t.Errorf("ai-title 应优先，得到 %q", hints["aaaa"].Title)
	}
	if hints["aaaa"].Project != "d-4rchive-Code-wbmux" {
		t.Errorf("项目 slug 应带出来，得到 %q", hints["aaaa"].Project)
	}
	if hints["bbbb"].Title != "帮我清一下回收站" {
		t.Errorf("无 ai-title 时应退回首条用户消息，得到 %q", hints["bbbb"].Title)
	}
	if _, ok := hints["cccc"]; ok {
		t.Error("找不到的会话不该出现在结果里")
	}
}

// TestOpenFolderPaths 守住界面「打开文件夹」依赖的目录字段：
// 分类、会话排行、其它占用都要给出可定位的真实路径。
func TestOpenFolderPaths(t *testing.T) {
	root := t.TempDir()
	mkFile(t, filepath.Join(root, "workspace", "sessions", "s1", "modify_backup", "a.txt"), 10, 20*24*time.Hour)
	mkFile(t, filepath.Join(root, "logs", "sandbox", "20260101", "cmd.jsonl"), 10, 48*time.Hour)
	mkFile(t, filepath.Join(root, "projects", "p1", "s1.jsonl"), 10, time.Hour)
	mkFile(t, filepath.Join(root, "logs", "main.log"), 10, 48*time.Hour)
	mkFile(t, filepath.Join(root, "workbuddy.db"), 10, time.Hour)

	rep, err := Scan(root, Options{Days: 14})
	if err != nil {
		t.Fatal(err)
	}
	want := map[Kind]string{
		KindBackups:       filepath.Join(root, "workspace", "sessions"),
		KindLogs:          filepath.Join(root, "logs"),
		KindSandboxLogs:   filepath.Join(root, "logs", "sandbox"),
		KindTraces:        filepath.Join(root, "traces"),
		KindClipboard:     filepath.Join(root, "clipboard-images"),
		KindChangesDetail: filepath.Join(root, "changes-detail"),
		KindFileHistory:   filepath.Join(root, "file-history"),
		KindEmptySessions: filepath.Join(root, "workspace", "sessions"),
	}
	for _, c := range rep.Categories {
		if c.Dir != want[c.Key] {
			t.Errorf("类别 %s 的 Dir = %q，期望 %q", c.Key, c.Dir, want[c.Key])
		}
	}

	sessions := Sessions(root, Options{Days: 14})
	if len(sessions) != 1 || sessions[0].Dir != filepath.Join(root, "workspace", "sessions", "s1") {
		t.Fatalf("会话目录字段不对：%+v", sessions)
	}

	others := Others(root)
	seen := map[string]string{}
	for _, o := range others {
		seen[o.Key] = o.Dir
	}
	if seen["projects"] != filepath.Join(root, "projects") {
		t.Errorf("projects 的 Dir = %q", seen["projects"])
	}
	if seen["db"] != root {
		t.Errorf("db 的 Dir = %q，期望数据根 %q", seen["db"], root)
	}
}
