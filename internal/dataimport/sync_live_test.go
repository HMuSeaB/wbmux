package dataimport

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/migrate"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// TestSyncLiveSQLite 需要本机装有带 better-sqlite3 的客户端（与 internal/migrate
// 的联调用例同款）；CI 上没装客户端，自动跳过。
func TestSyncLiveSQLite(t *testing.T) {
	probe := variant.DefaultProbe()
	if _, err := findSQLiteRuntime(probe); err != nil {
		t.Skip("本机没有带 better-sqlite3 的 WorkBuddy 客户端，跳过 SQLite 联调")
	}
	dir := t.TempDir()
	restore := config.SetRoot(dir)
	defer restore()

	src := filepath.Join(dir, "sales.xlsx")
	writeTestXLSX(t, src)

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

	res, err := SyncJob(probe, job)
	if err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	if res.Seen != 2 || res.Inserted != 2 || res.Skipped != 0 {
		t.Fatalf("首次同步结果异常: %+v", res)
	}
	if !res.Created || len(res.AddedColumns) != 0 {
		t.Errorf("首次同步应标记新建表且不算结构变化: %+v", res)
	}
	dbPath, _ := ResolveDBPath(job)
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("SQLite 文件未生成: %v", err)
	}

	// 第二次同步：数据没变，全部按去重主键跳过。
	job, _, _ = FindJob(job.ID)
	res2, err := SyncJob(probe, job)
	if err != nil {
		t.Fatalf("二次同步失败: %v", err)
	}
	if res2.Inserted != 0 || res2.Skipped != 2 {
		t.Fatalf("二次同步应全部跳过: %+v", res2)
	}

	rows, err := migrate.QueryDB(probe, variant.CN, dbPath,
		`SELECT "订单号", "金额", "日期", "完成" FROM "sales" ORDER BY "订单号"`)
	if err != nil {
		t.Fatalf("回读失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("库中应有 2 行，得到 %d: %+v", len(rows), rows)
	}
	if rows[0]["订单号"] != "A001" || rows[0]["金额"] != 12.5 || rows[0]["日期"] != "2024-01-01" || rows[0]["完成"] != float64(1) {
		t.Errorf("第一行内容异常: %#v", rows[0])
	}

	// 换一份加了新列、加了一行的 CSV 再导：自动补列，旧行按主键跳过。
	src2 := filepath.Join(dir, "sales2.csv")
	if err := os.WriteFile(src2, []byte("订单号,金额,日期,备注,完成,城市\nA001,999,2024-01-01,x,1,深圳\nA003,30,2024-01-03,z,0,上海\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateJob(job.ID, func(j *Job) error {
		j.Source = src2
		j.LastRunAt = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	job, _, _ = FindJob(job.ID)
	res3, err := SyncJob(probe, job)
	if err != nil {
		t.Fatalf("第三次同步失败: %v", err)
	}
	if res3.Inserted != 1 || res3.Skipped != 1 {
		t.Fatalf("加列增量同步结果异常: %+v", res3)
	}
	if len(res3.AddedColumns) != 1 || res3.AddedColumns[0] != "城市" {
		t.Errorf("应报告新增列 城市，得到 %+v", res3.AddedColumns)
	}
	rows, err = migrate.QueryDB(probe, variant.CN, dbPath,
		`SELECT "订单号", "城市", "金额" FROM "sales" ORDER BY "订单号"`)
	if err != nil {
		t.Fatalf("回读加列后数据失败: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("加列后应有 3 行，得到 %d: %+v", len(rows), rows)
	}
	if rows[0]["订单号"] != "A001" || rows[2]["订单号"] != "A003" || rows[2]["城市"] != "上海" {
		t.Errorf("加列后数据异常: %+v", rows)
	}
	if rows[0]["城市"] != nil {
		t.Errorf("旧行在新增列上应为 NULL，得到 %#v", rows[0]["城市"])
	}

	// 失败路径：源表主键列消失时，字段应记录错误而不是静默成功。
	if err := os.WriteFile(src2, []byte("别的列,金额\nA001,1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	job, _, _ = FindJob(job.ID)
	if _, err := SyncJob(probe, job); err == nil {
		t.Error("主键列消失应报错")
	}
	job, _, _ = FindJob(job.ID)
	if job.LastStatus != "error" || job.LastError == "" {
		t.Errorf("失败应回写任务状态: %+v", job)
	}
}
