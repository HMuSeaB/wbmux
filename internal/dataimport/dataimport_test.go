package dataimport

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
)

func TestNormalizeHeaders(t *testing.T) {
	got := normalizeHeaders([]any{"  订单号 ", "", "金额", "金额", "_wbmux_row_key", "1.5"})
	want := []string{"订单号", "column_2", "金额", "金额_2", "src__wbmux_row_key", "1.5"}
	if len(got) != len(want) {
		t.Fatalf("列数 = %d, 期望 %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 列 = %q, 期望 %q", i, got[i], want[i])
		}
	}
}

func TestDefaultTableName(t *testing.T) {
	// 只用文件名本身，不带盘符路径：filepath.Base 按当前平台分隔符工作，
	// 写 Windows 反斜杠路径的用例在 Linux CI 上会把整段路径当文件名。
	cases := map[string]string{
		"销售 报表-2026.xlsx": "销售_报表_2026",
		"2026sales.csv":   "t_2026sales",
		"___.csv":         "table",
	}
	for in, want := range cases {
		if got := DefaultTableName(in); got != want {
			t.Errorf("DefaultTableName(%q) = %q, 期望 %q", in, got, want)
		}
	}
	if !validIdentifier("销售_2026") {
		t.Error("中文表名应合法")
	}
	if validIdentifier("sqlite_master") || validIdentifier("_wbmux_x") || validIdentifier("a-b") {
		t.Error("保留前缀/非法字符应被拒绝")
	}
}

func TestParseCSV(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sales.csv")
	content := "\ufeff订单号,金额,金额,\nA001, 12.5 ,x,1\nA002,20,y,2\n\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tbl, err := ParseFile(p, "")
	if err != nil {
		t.Fatal(err)
	}
	wantHeaders := []string{"订单号", "金额", "金额_2", "column_4"}
	for i, h := range wantHeaders {
		if tbl.Headers[i] != h {
			t.Errorf("表头 %d = %q, 期望 %q", i, tbl.Headers[i], h)
		}
	}
	if len(tbl.Rows) != 2 {
		t.Fatalf("行数 = %d, 期望 2", len(tbl.Rows))
	}
	if tbl.Rows[0][0] != "A001" || tbl.Rows[0][1] != " 12.5 " || tbl.Rows[0][2] != "x" || tbl.Rows[0][3] != "1" {
		t.Errorf("第一行 = %#v", tbl.Rows[0])
	}
}

func TestParseCSVExtraColumnError(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bad.csv")
	if err := os.WriteFile(p, []byte("a,b\n1,2,3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseFile(p, ""); err == nil || !strings.Contains(err.Error(), "多于表头") {
		t.Fatalf("应报告列数多于表头，得到 %v", err)
	}
}

func writeTestXLSX(t *testing.T, filePath string) {
	t.Helper()
	files := map[string]string{
		"xl/workbook.xml": `<workbook><workbookPr date1904="0"/><sheets><sheet name="销售" sheetId="1" r:id="rId1"/><sheet name="其它" sheetId="2" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships>
<Relationship Id="rId1" Type="x/worksheet" Target="worksheets/sheet1.xml"/>
<Relationship Id="rId2" Type="x/worksheet" Target="worksheets/sheet2.xml"/>
</Relationships>`,
		"xl/sharedStrings.xml": `<sst>
<si><t>订单号</t></si>
<si><t>金额</t></si>
<si><r><t>日</t></r><r><t>期</t></r><rPh sb="0" eb="1"><t>注音</t></rPh></si>
<si><t>A001</t></si>
<si><t>A002</t></si>
<si><t>备注</t></si>
<si><t>完成</t></si>
</sst>`,
		"xl/styles.xml": `<styleSheet>
<numFmts count="1"><numFmt numFmtId="164" formatCode="yyyy-mm-dd hh:mm:ss"/></numFmts>
<cellXfs count="3">
<xf numFmtId="0"/><xf numFmtId="14"/><xf numFmtId="164"/>
</cellXfs>
</styleSheet>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData>
<row r="1">
<c r="A1" t="s"><v>0</v></c>
<c r="B1" t="s"><v>1</v></c>
<c r="C1" t="s"><v>2</v></c>
<c r="D1" t="s"><v>5</v></c>
<c r="E1" t="s"><v>6</v></c>
</row>
<row r="2">
<c r="A2" t="s"><v>3</v></c>
<c r="B2"><v>12.5</v></c>
<c r="C2" s="1"><v>45292</v></c>
<c r="D2" t="inlineStr"><is><t>首单</t></is></c>
<c r="E2" t="b"><v>1</v></c>
</row>
<row r="3">
<c r="A3" t="s"><v>4</v></c>
<c r="B3"><v>20</v></c>
<c r="C3" s="2"><v>45293.5</v></c>
<c r="E3" t="b"><v>0</v></c>
</row>
<row r="4"></row>
</sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml": `<worksheet><sheetData>
<row r="1"><c r="A1" t="inlineStr"><is><t>其它列</t></is></c></row>
<row r="2"><c r="A2"><v>7</v></c></row>
</sheetData></worksheet>`,
	}
	zf, err := os.Create(filePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestParseXLSX(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sales.xlsx")
	writeTestXLSX(t, p)

	tbl, err := ParseFile(p, "")
	if err != nil {
		t.Fatal(err)
	}
	wantHeaders := []string{"订单号", "金额", "日期", "备注", "完成"}
	if len(tbl.Headers) != len(wantHeaders) {
		t.Fatalf("表头 = %v", tbl.Headers)
	}
	for i, h := range wantHeaders {
		if tbl.Headers[i] != h {
			t.Errorf("表头 %d = %q, 期望 %q", i, tbl.Headers[i], h)
		}
	}
	if len(tbl.Rows) != 2 {
		t.Fatalf("行数 = %d, 期望 2", len(tbl.Rows))
	}
	r0 := tbl.Rows[0]
	if r0[0] != "A001" || r0[1] != 12.5 || r0[2] != "2024-01-01" || r0[3] != "首单" || r0[4] != true {
		t.Errorf("第一行 = %#v", r0)
	}
	r1 := tbl.Rows[1]
	if r1[0] != "A002" || r1[1] != 20.0 || r1[2] != "2024-01-02 12:00:00" || r1[3] != nil || r1[4] != false {
		t.Errorf("第二行 = %#v", r1)
	}

	// 指定工作表名
	tbl2, err := ParseFile(p, "其它")
	if err != nil {
		t.Fatal(err)
	}
	if len(tbl2.Headers) != 1 || tbl2.Headers[0] != "其它列" || len(tbl2.Rows) != 1 || tbl2.Rows[0][0] != 7.0 {
		t.Errorf("第二张表解析错误: %+v", tbl2)
	}
	if _, err := ParseFile(p, "不存在"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Errorf("缺失工作表应报错，得到 %v", err)
	}
}

func TestComputeRowKeys(t *testing.T) {
	tbl := &Table{
		Headers: []string{"订单号", "金额"},
		Rows: [][]any{
			{"A001", 12.5},
			{"A002", "12.5"}, // 字符串与数字不同
			{"A001", 12.5},   // 与第一行重复
		},
	}
	keys, err := computeRowKeys(tbl, nil)
	if err != nil {
		t.Fatal(err)
	}
	if keys[0] != keys[2] {
		t.Error("完全相同的行应得到同一个键")
	}
	if keys[0] == keys[1] {
		t.Error("数字 12.5 与字符串 \"12.5\" 不应同键")
	}

	keyed, err := computeRowKeys(tbl, []string{"订单号"})
	if err != nil {
		t.Fatal(err)
	}
	if keyed[0] != keyed[2] {
		t.Error("按订单号去重时，同订单号应是同一键")
	}
	if keyed[0] == keyed[1] {
		t.Error("不同订单号不应同键")
	}
	if _, err := computeRowKeys(tbl, []string{"不存在"}); err == nil {
		t.Error("主键列不在表头应报错")
	}
}

func TestJobStoreAndDue(t *testing.T) {
	dir := t.TempDir()
	restore := config.SetRoot(dir)
	defer restore()

	src := filepath.Join(dir, "sales.csv")
	if err := os.WriteFile(src, []byte("订单号,金额\nA001,12.5\nA002,20\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	job, err := AddJob(Job{
		Name:            "销售同步",
		Source:          src,
		Table:           "sales",
		KeyColumns:      []string{"订单号"},
		IntervalMinutes: 60,
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if job.ID == "" || job.LastRunAt != nil {
		t.Fatalf("任务初始化异常: %+v", job)
	}

	if _, err := AddJob(Job{Source: src, Table: "b", KeyColumns: []string{"不存在"}}); err == nil {
		t.Error("不存在的主键列应被拒绝")
	}
	if _, err := AddJob(Job{Source: src, Table: "bad table"}); err == nil {
		t.Error("非法表名应被拒绝")
	}

	// 未跑过 → 到点
	due, err := DueJobs(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].ID != job.ID {
		t.Fatalf("首次调度应包含新任务: %+v", due)
	}

	// 刚跑过 → 未到点
	now := time.Now()
	if _, err := UpdateJob(job.ID, func(j *Job) error {
		j.LastRunAt = &now
		j.LastStatus = "ok"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if due, _ := DueJobs(now.Add(30 * time.Minute)); len(due) != 0 {
		t.Errorf("间隔内不应再次到期: %+v", due)
	}
	if due, _ := DueJobs(now.Add(61 * time.Minute)); len(due) != 1 {
		t.Errorf("超过间隔应再次到期: %+v", due)
	}

	// 禁用后不参与调度；手动任务不参与调度
	if _, err := UpdateJob(job.ID, func(j *Job) error { j.Enabled = false; return nil }); err != nil {
		t.Fatal(err)
	}
	if due, _ := DueJobs(now.Add(2 * time.Hour)); len(due) != 0 {
		t.Errorf("停用任务不应到期: %+v", due)
	}
	if _, err := UpdateJob(job.ID, func(j *Job) error { j.Enabled = true; j.IntervalMinutes = 0; return nil }); err != nil {
		t.Fatal(err)
	}
	if due, _ := DueJobs(now.Add(2 * time.Hour)); len(due) != 0 {
		t.Errorf("手动任务不应到期: %+v", due)
	}

	found, ok, err := FindJob("销售同步")
	if err != nil || !ok || found.ID != job.ID {
		t.Errorf("按名称查找失败: %v %v %+v", err, ok, found)
	}
	removed, ok, err := RemoveJob(job.ID)
	if err != nil || !ok || removed.ID != job.ID {
		t.Errorf("删除任务失败: %v %v", err, ok)
	}
	st, err := LoadJobs()
	if err != nil || len(st.Jobs) != 0 {
		t.Errorf("删除后应无任务: %v %+v", err, st.Jobs)
	}
}
