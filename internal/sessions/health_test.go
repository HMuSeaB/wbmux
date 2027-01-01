package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeWBHealthFixture 造一份最小 WB 会话正文。
//
// 只放画像会看的行：ai-title、context-usage、带图的 user message、
// assistant 文本、一次 Edit 调用。够验证"上下文峰值/媒体/行数"和交接提取。
func writeWBHealthFixture(t *testing.T, body string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "projects", "d-proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "sess-1.jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScanWBHealth(t *testing.T) {
	body := strings.Join([]string{
		`{"type":"ai-title","aiTitle":"修启动卡顿","timestamp":1000}`,
		`{"type":"message","role":"user","timestamp":1001,"content":[{"type":"input_text","text":"<system-reminder data-role=\"user-context\">OS: win32</system-reminder>"},{"type":"input_text","text":"<user_query>帮我看看启动卡顿</user_query>"},{"type":"input_image","image":{"type":"image_blob_ref","size":200000}},{"type":"image_blob_ref","size":50000}]}`,
		`{"type":"context-usage","contextTokens":120000,"timestamp":1002}`,
		`{"type":"context-usage","contextTokens":350000,"timestamp":1003}`,
		`{"type":"function_call","name":"Edit","arguments":"{\"file_path\":\"D:/p/a.go\",\"old_string\":\"a\",\"new_string\":\"b\"}","timestamp":1004}`,
		`{"type":"message","role":"assistant","timestamp":1005,"content":[{"type":"output_text","text":"已经修好了，原因在 ports.go"}]}`,
		`{"type":"message","role":"user","timestamp":1006,"content":[{"type":"input_text","text":"<user_query>再确认一下</user_query>"}]}`,
	}, "\n") + "\n"

	p := writeWBHealthFixture(t, body)
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	h := scanWBHealth(p, fi.Size())
	if h.MaxContextTokens != 350000 {
		t.Errorf("上下文峰值该取最大 350000，实际 %d", h.MaxContextTokens)
	}
	if h.Images != 2 {
		t.Errorf("图片该数 2 张，实际 %d", h.Images)
	}
	if h.MediaBytes != 250000 {
		t.Errorf("媒体字节该 250000，实际 %d", h.MediaBytes)
	}
	if h.Lines != 7 {
		t.Errorf("行数该 7，实际 %d", h.Lines)
	}
	if !h.BigContext {
		t.Error("350k 该标大上下文")
	}
	if h.HugeFile {
		t.Error("小文件不该标超大文件")
	}
	// 文件大小达到阈值时才标 HugeFile。
	h2 := scanWBHealth(p, HugeFileBytes)
	if !h2.HugeFile {
		t.Error("传进来的大小达到阈值该标超大文件")
	}
}

func TestAutoPickSession(t *testing.T) {
	now := int64(1_800_000_000_000)
	day := int64(24 * 3600 * 1000)
	big := &Health{BigContext: true}
	media := &Health{MediaHeavy: true}
	huge := &Health{HugeFile: true}

	cases := []struct {
		name string
		s    Session
		want bool
	}{
		{"候选自动勾选", Session{Rank: 3, Candidate: true, Health: &Health{}, UpdatedMs: now - 10*day}, true},
		{"大上下文自动勾选", Session{Rank: 3, Health: big, UpdatedMs: now - 10*day}, true},
		{"媒体多自动勾选", Session{Rank: 3, Health: media, UpdatedMs: now - 10*day}, true},
		{"超大文件自动勾选", Session{Rank: 3, Health: huge, UpdatedMs: now - 10*day}, true},
		{"保底名次内不勾选", Session{Rank: 1, Health: big, UpdatedMs: now - 10*day, CreatedMs: now - 30*day}, false},
		{"24小时内新建不勾选", Session{Rank: 3, Candidate: true, Health: big, UpdatedMs: now - 10*day, CreatedMs: now - 3600*1000}, false},
		{"运行中的不勾选", Session{Rank: 3, Candidate: true, Kind: "working", Health: big, UpdatedMs: now - 10*day, CreatedMs: now - 30*day}, false},
		{"无画像不勾选", Session{Rank: 3, Candidate: true, UpdatedMs: now - 10*day}, false},
		{"普通旧会话不勾选", Session{Rank: 3, Health: &Health{}, UpdatedMs: now - 10*day}, false},
	}
	for _, c := range cases {
		if got := autoPickSession(&c.s, 1, now); got != c.want {
			t.Errorf("%s：该 %v，实际 %v", c.name, c.want, got)
		}
	}
}

func TestWBRowPlanCoversTables(t *testing.T) {
	idx := &Index{Sessions: []Session{
		mkSessionV("w1", VendorWBCN, `/x/.workbuddy/workbuddy.db`, true, 0),
		mkSessionV("w2", VendorWBCN, `/x/.workbuddy/workbuddy.db`, false, 0),
	}}
	plan := BuildRowPlan(idx)
	if len(plan.Targets) != 1 || plan.Targets[0].ID != "w1" {
		t.Fatalf("该挑出 w1，实际 %+v", plan.Targets)
	}
	got := plan.Targets[0].Tables
	names := map[string]bool{}
	for _, tb := range got {
		names[tb.Name] = true
	}
	for _, want := range []string{"session_usage_credit", "session_turn_interruptions", "session_model_switch_events", "session_usage", "sessions"} {
		if !names[want] {
			t.Errorf("WB 删行漏了表 %s", want)
		}
	}
	if got[len(got)-1].Name != "sessions" {
		t.Errorf("主表 sessions 该最后删，实际最后是 %s", got[len(got)-1].Name)
	}
}

func TestBuildRowPlanForIDs(t *testing.T) {
	idx := &Index{Sessions: []Session{
		mkSessionV("a", VendorWBCN, `/x/.workbuddy/workbuddy.db`, false, 0),
		mkSessionV("b", VendorCodex, `/x/.codex/r.jsonl`, false, 0),
		mkSessionV("c", VendorZCode, `/x/.zcode/db.sqlite`, false, 0),
	}}
	plan := BuildRowPlanForIDs(idx, []string{"a", "b", "c", "missing"})
	if len(plan.Targets) != 2 {
		t.Fatalf("该放行 a/c 两条，实际 %+v", plan.Targets)
	}
	for _, tg := range plan.Targets {
		if tg.ID == "b" {
			t.Fatal("Codex 不该被放行")
		}
		if len(tg.Tables) == 0 {
			t.Errorf("%s 该带删表清单", tg.ID)
		}
	}
	if len(plan.Refused) != 1 || plan.Refused[0].ID != "b" {
		t.Fatalf("该拒绝 b 一条，实际 %+v", plan.Refused)
	}
}

func TestBuildRowPlanForPicksDistinguishesVendor(t *testing.T) {
	// 实测同一个 id 会同时出现在 wb-cn 与 wb-intl：带 vendor 的 picks
	// 只该删点名的那一侧，不能连带删掉另一侧的副本。
	idx := &Index{Sessions: []Session{
		mkSessionV("same", VendorWBCN, `/x/.workbuddy/workbuddy.db`, false, 0),
		mkSessionV("same", VendorWBIntl, `/x/.workbuddy-ai/workbuddy.db`, false, 0),
	}}
	plan := BuildRowPlanForPicks(idx, []PickRef{{ID: "same", Vendor: VendorWBCN}})
	if len(plan.Targets) != 1 || plan.Targets[0].Vendor != VendorWBCN {
		t.Fatalf("只该删 wb-cn 那条，实际 %+v", plan.Targets)
	}
	// 不带 vendor 的旧调用（纯 id）匹配两侧。
	all := BuildRowPlanForPicks(idx, []PickRef{{ID: "same"}})
	if len(all.Targets) != 2 {
		t.Fatalf("纯 id 该匹配两条，实际 %d", len(all.Targets))
	}
}

func TestDetectCurrent(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "d-proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	oldP := filepath.Join(proj, "old-session.jsonl")
	newP := filepath.Join(proj, "new-session.jsonl")
	if err := os.WriteFile(oldP, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newP, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_ = os.Chtimes(oldP, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	_ = os.Chtimes(newP, now, now)

	cur, err := DetectCurrent(func(Vendor) string { return root }, 0)
	if err != nil {
		t.Fatal(err)
	}
	if cur.ID != "new-session" {
		t.Fatalf("该识别到最新写入的 new-session，实际 %+v", cur)
	}

	// 都超过 30 分钟窗口 → 不该认成"当前对话"。
	// old 要比 new 更旧：两个文件若同一 mtime，DetectRecent 遇到 mt 相等时
	// 取先遍历到的那个（map 顺序随机），断言会变成偶发失败。
	_ = os.Chtimes(oldP, now.Add(-3*time.Hour), now.Add(-3*time.Hour))
	_ = os.Chtimes(newP, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	if _, err := DetectCurrent(func(Vendor) string { return root }, 0); err == nil {
		t.Fatal("超过活跃窗口该报错")
	}

	// DetectRecent 不设窗口：2 小时前的会话照样返回，只是标记为不活跃。
	// 面板的「当前对话」卡片靠它——用户切回几小时前的对话阅读时，
	// 不能显示"未检测到"（2026-12-30 用户报）。
	rec, err := DetectRecent(func(Vendor) string { return root })
	if err != nil {
		t.Fatalf("DetectRecent 不该因超窗报错: %v", err)
	}
	if rec.ID != "new-session" {
		t.Fatalf("DetectRecent 该取最近写入的 new-session，实际 %+v", rec)
	}
	if rec.Active {
		t.Fatalf("2 小时前写入不该算 Active: %+v", rec)
	}
	if rec.AgeSec < 3600 || rec.AgeSec > 3*3600 {
		t.Fatalf("AgeSec 该约 7200 秒，实际 %d", rec.AgeSec)
	}
}

func TestHandoffExtractDocumentAndSave(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "projects", "d-proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := strings.Join([]string{
		`{"type":"ai-title","aiTitle":"修启动卡顿","timestamp":1000}`,
		`{"type":"message","role":"user","timestamp":1001,"content":[{"type":"input_text","text":"<system-reminder data-role=\"user-context\">OS: win32</system-reminder>"},{"type":"input_text","text":"<user_query>帮我看看启动卡顿</user_query>"}]}`,
		`{"type":"function_call","name":"Edit","arguments":"{\"file_path\":\"D:/p/a.go\"}","timestamp":1002}`,
		`{"type":"function_call","name":"Write","arguments":"{\"file_path\":\"D:/p/b.go\",\"content\":\"x\"}","timestamp":1003}`,
		`{"type":"function_call","name":"Bash","arguments":"{\"command\":\"go test ./...\"}","timestamp":1004}`,
		`{"type":"message","role":"assistant","timestamp":1005,"content":[{"type":"output_text","text":"已经修好了，原因在 ports.go"}]}`,
		`{"type":"message","role":"user","timestamp":1006,"content":[{"type":"input_text","text":"<user_query>再确认一下</user_query>"}]}`,
	}, "\n") + "\n"
	p := filepath.Join(dir, "sess-1.jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	h, err := parseHandoff(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.UserTurns) != 2 || h.UserTurns[0] != "帮我看看启动卡顿" || h.UserTurns[1] != "再确认一下" {
		t.Fatalf("用户诉求提取不对：%v", h.UserTurns)
	}
	if len(h.AssistantTurns) != 1 || !strings.Contains(h.AssistantTurns[0], "已经修好了") {
		t.Fatalf("最后结论不对：%q", h.AssistantTurns)
	}
	if len(h.Files) != 2 || h.Files[0] != "D:/p/a.go" || h.Files[1] != "D:/p/b.go" {
		t.Fatalf("改动文件不对：%v", h.Files)
	}
	if len(h.Commands) != 1 || h.Commands[0] != "go test ./..." {
		t.Fatalf("关键命令不对：%v", h.Commands)
	}
	if !h.Interrupted || h.LastUser != "再确认一下" {
		t.Fatalf("该判定为中断在用户提问：interrupted=%v last=%q", h.Interrupted, h.LastUser)
	}

	meta := Session{ID: "sess-1", Vendor: VendorWBCN, Title: "修启动卡顿", ProjectRaw: "D:/p"}
	doc := h.Document(meta, "把清理按钮接上", time.Now())
	for _, want := range []string{"会话交接：修启动卡顿", "帮我看看启动卡顿", "再确认一下", "已经修好了",
		"D:/p/a.go", "D:/p/b.go", "go test ./...", "把清理按钮接上", "会话中断在用户的最新提问上"} {
		if !strings.Contains(doc, want) {
			t.Errorf("交接文档里该有 %q", want)
		}
	}
	if strings.Contains(doc, "system-reminder") {
		t.Error("注入的系统上下文不该出现在交接文档里")
	}

	// SaveHandoff：落盘 + 短提示词（不含长记录）+ 列表 + 读取 + 路径穿越拒绝。
	idx := &Index{Sessions: []Session{meta}}
	outDir := filepath.Join(root, "handoffs")
	saved, err := SaveHandoff(idx, meta.ID, func(Vendor) string { return root }, "继续修启动卡顿", outDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(saved.Prompt, saved.FilePath) || !strings.Contains(saved.Prompt, "继续修启动卡顿") {
		t.Fatalf("短提示词该包含文档路径与下一步指令：%q", saved.Prompt)
	}
	if strings.Contains(saved.Prompt, "帮我看看启动卡顿") {
		t.Errorf("短提示词不该包含长会话记录：%q", saved.Prompt)
	}
	raw, err := os.ReadFile(saved.FilePath)
	if err != nil {
		t.Fatalf("交接文档没落盘：%v", err)
	}
	if !strings.Contains(string(raw), "帮我看看启动卡顿") {
		t.Error("落盘的文档里该有用户诉求")
	}
	items, err := ListHandoffs(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Title != "修启动卡顿" || items[0].File != saved.FileName {
		t.Fatalf("交接列表不对：%+v", items)
	}
	md, err := ReadHandoff(outDir, saved.FileName)
	if err != nil || !strings.Contains(md, "会话交接") {
		t.Fatalf("读取交接失败：%v", err)
	}
	for _, bad := range []string{"../config.json", "handoff_x/../x.md", "config.json"} {
		if _, err := ReadHandoff(outDir, bad); err == nil {
			t.Errorf("非法文件名 %q 该被拒绝", bad)
		}
	}
}

// 同一个会话重复生成交接时：磁盘只保留最新一份，列表也按会话去重。
func TestHandoffListDedupAndPrune(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "projects", "d-proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"ai-title","aiTitle":"修启动卡顿","timestamp":1000}` + "\n" +
		`{"type":"message","role":"user","timestamp":1001,"content":[{"type":"input_text","text":"<user_query>帮我看看</user_query>"}]}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "sess-1.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	idx := &Index{Sessions: []Session{{ID: "sess-1", Vendor: VendorWBCN, Title: "修启动卡顿", ProjectRaw: "D:/p"}}}
	outDir := filepath.Join(root, "handoffs")

	first, err := SaveHandoff(idx, "sess-1", func(Vendor) string { return root }, "", outDir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := SaveHandoff(idx, "sess-1", func(Vendor) string { return root }, "继续", outDir)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != second.FileName {
		t.Fatalf("重复生成应只保留最新一份，实际 %v（first=%s second=%s）", entries, first.FileName, second.FileName)
	}

	// 历史残留的重复文件：列表只展示最新一条，不因磁盘旧文件刷屏。
	for _, name := range []string{"handoff_sess-1_20260101_000001.md", "handoff_sess-1_20260101_000002.md"} {
		p := filepath.Join(outDir, name)
		if err := os.WriteFile(p, []byte("# 会话交接：旧快照（sess-1）\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-48 * time.Hour)
		_ = os.Chtimes(p, old, old)
	}
	items, err := ListHandoffs(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].File != second.FileName {
		t.Fatalf("列表应按会话去重只留最新，实际 %+v", items)
	}
}

// TestDeleteAndCleanHandoffs 钉住交接文档的清理：单个删除挡路径穿越/非交接文件；
// CleanHandoffs 按时间保留最近 keep 份，连同会话历史旧版一起删，非交接文件不碰。
func TestDeleteAndCleanHandoffs(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	names := []string{
		"handoff_aaaa1111_20261230_100001.md",
		"handoff_aaaa1111_20261230_100002.md",
		"handoff_bbbb2222_20261230_100003.md",
		"handoff_cccc3333_20261230_100004.md",
	}
	for i, n := range names {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("# 会话交接：x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(p, ts, ts)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"", "../x.md", "handoff_/x.md", "notes.md", "handoff_x.txt"} {
		if err := DeleteHandoff(dir, bad); err == nil {
			t.Errorf("非法文件名 %q 该被拒绝", bad)
		}
	}

	removed, freed, err := CleanHandoffs(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 || freed <= 0 {
		t.Fatalf("应删 2 份旧交接，实际 removed=%d freed=%d", removed, freed)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 3 { // 最近 2 份 + notes.md
		t.Fatalf("应剩 3 个文件（2 交接 + notes.md），实际 %v", entries)
	}
	for _, e := range entries {
		if e.Name() == names[0] || e.Name() == names[1] {
			t.Errorf("最旧的两份该被清掉：%s", e.Name())
		}
	}

	if err := DeleteHandoff(dir, names[3]); err != nil {
		t.Fatalf("单个删除应成功: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, names[3])); !os.IsNotExist(err) {
		t.Fatal("删除后文件不该还在")
	}
	// 清空：交接全删，其它文件保留
	if _, _, err := CleanHandoffs(dir, 0); err != nil {
		t.Fatal(err)
	}
	entries, _ = os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "notes.md" {
		t.Fatalf("keep=0 应清空所有交接但保留其它文件，实际 %v", entries)
	}
}
