package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/HMuSeaB/wbmux/internal/dataimport"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// cmdData 管理"Excel/CSV → SQLite"的定时导入任务。
func cmdData(args []string) error {
	f := newFlags()
	c := addCommon(f)
	f.Alias("h", "help")
	help := f.Bool("help", false)
	jsonOut := f.Bool("json", false)
	all := f.Bool("all", false)
	source := f.String("source", "")
	table := f.String("table", "")
	name := f.String("name", "")
	sheet := f.String("sheet", "")
	dbPath := f.String("db", "")
	keyCols := f.List("key")
	every := f.String("every", "0")
	disabled := f.Bool("disabled", false)
	tick := f.String("tick", "30s")

	if err := f.Parse(args); err != nil {
		return err
	}
	u, err := newUIWith(c)
	if err != nil {
		return err
	}
	if *help || len(f.Args) == 0 {
		printDataHelp(u)
		return nil
	}
	sub := strings.ToLower(f.Args[0])
	rest := f.Args[1:]

	switch sub {
	case "add":
		return cmdDataAdd(u, *source, *table, *name, *sheet, *dbPath, *keyCols, *every, *disabled)
	case "list", "ls":
		return cmdDataList(u, *jsonOut)
	case "sync":
		return cmdDataSync(u, rest, *all, *jsonOut)
	case "remove", "rm":
		if len(rest) != 1 {
			return fmt.Errorf("用法：wbmux data remove <任务ID或名称>")
		}
		removed, ok, err := dataimport.RemoveJob(rest[0])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("找不到任务 %q", rest[0])
		}
		u.ok(fmt.Sprintf("已删除任务「%s」（%s）；已导入的 SQLite 数据未改动", removed.Name, removed.ID))
		return nil
	case "run":
		tk, err := time.ParseDuration(strings.TrimSpace(*tick))
		if err != nil || tk <= 0 {
			return fmt.Errorf("--tick 需要正的时间，如 30s、5m")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		u.info("数据导入调度已启动，按 --every 间隔自动同步（Ctrl+C 退出）")
		dataimport.RunScheduler(ctx, variant.DefaultProbe(), tk, func(format string, a ...any) {
			u.info(fmt.Sprintf(format, a...))
		})
		return nil
	default:
		return fmt.Errorf("未知子命令 %q，试试 `wbmux data help`", sub)
	}
}

func printDataHelp(u *ui) {
	fmt.Fprint(u.w, `用法: wbmux data <子命令> [选项]
把 Excel / CSV 定时增量导入 SQLite，供 Metabase / Superset 等 BI 直接读库。

子命令:
  add --source <文件>      新增导入任务（.xlsx / .csv / .tsv）
  list                     列出任务与最近一次结果
  sync <任务> | --all      立即同步一个或全部任务（幂等去重）
  remove <任务>            删除任务（不删已导入的数据）
  run [--tick 30s]         前台常驻，按 --every 间隔自动同步

add 选项:
  --source <路径>          数据源文件
  --table <名>             目标表名（默认由文件名推导）
  --name <名>              任务显示名（默认同表名）
  --sheet <名>             xlsx 工作表名（默认第一个）
  --db <路径>              SQLite 文件（默认 ~/.wbmux/data/dashboard.db）
  --key <列1,列2>          去重主键列；不填则整行内容去重
  --every <间隔>           自动同步间隔，整数为分钟，可带 m/h（0=仅手动）
  --disabled               创建后先不参与定时同步

其它: --json 输出 JSON；--color auto|always|never

去重与结构变化:
  · 每条记录按去重键生成主键 _wbmux_row_key，重复运行/重复行不会重复进库。
  · 源表新增列自动 ALTER TABLE ADD COLUMN；旧列消失时保留原列与原数据。
  · 全程本地确定性逻辑，不调用大模型、不消耗积分。
`)
}

func cmdDataAdd(u *ui, source, table, name, sheet, dbPath string, keys []string, every string, disabled bool) error {
	if strings.TrimSpace(source) == "" {
		return fmt.Errorf("缺少 --source <文件>，例如 `wbmux data add --source 销售.xlsx --table sales --key 订单号 --every 60`")
	}
	mins, err := parseIntervalMinutes(every)
	if err != nil {
		return err
	}
	var flatKeys []string
	for _, k := range keys {
		for _, part := range strings.Split(k, ",") {
			if p := strings.TrimSpace(part); p != "" {
				flatKeys = append(flatKeys, p)
			}
		}
	}
	job, err := dataimport.AddJob(dataimport.Job{
		Name:            name,
		Source:          source,
		Sheet:           sheet,
		Table:           table,
		DBPath:          dbPath,
		KeyColumns:      flatKeys,
		IntervalMinutes: mins,
		Enabled:         !disabled,
	})
	if err != nil {
		return err
	}
	resolvedDB, _ := dataimport.ResolveDBPath(job)
	u.title("已新增数据导入任务")
	u.kv("任务", fmt.Sprintf("%s  (%s)", job.Name, job.ID))
	u.kv("数据源", job.Source)
	if job.Sheet != "" {
		u.kv("工作表", job.Sheet)
	}
	u.kv("目标表", job.Table)
	u.kv("数据库", resolvedDB)
	if len(job.KeyColumns) > 0 {
		u.kv("去重主键", strings.Join(job.KeyColumns, ", "))
	} else {
		u.kv("去重主键", "（整行内容）")
	}
	if job.IntervalMinutes > 0 && job.Enabled {
		u.kv("自动同步", fmt.Sprintf("每 %d 分钟", job.IntervalMinutes))
	} else {
		u.kv("自动同步", "关闭（仅手动）")
	}
	u.blank()
	u.info(fmt.Sprintf("现在可以运行 `wbmux data sync %s` 立即导入一次，或 `wbmux data run` 常驻等待定时同步", job.ID))
	return nil
}

func cmdDataList(u *ui, jsonOut bool) error {
	st, err := dataimport.LoadJobs()
	if err != nil {
		return err
	}
	dataimport.SortJobs(st.Jobs)
	if jsonOut {
		return writeJSONTo(u, st)
	}
	defaultDB, _ := dataimport.DefaultDBPath()
	if len(st.Jobs) == 0 {
		u.info("还没有数据导入任务；用 `wbmux data add --source <文件>` 创建")
		u.info("默认 SQLite 输出：" + defaultDB)
		return nil
	}
	u.title("数据导入任务")
	for _, j := range st.Jobs {
		line := fmt.Sprintf("%s  %s  →  %s.%s", j.ID, j.Name, filepathDBShort(j.DBPath, defaultDB), j.Table)
		u.bullet(line)
		if j.IntervalMinutes > 0 && j.Enabled {
			u.kv("  自动同步", fmt.Sprintf("每 %d 分钟", j.IntervalMinutes))
		} else {
			u.kv("  自动同步", "关闭（仅手动）")
		}
		u.kv("  数据源", j.Source)
		if len(j.KeyColumns) > 0 {
			u.kv("  去重主键", strings.Join(j.KeyColumns, ", "))
		}
		if j.LastRunAt != nil {
			when := j.LastRunAt.Local().Format("2006-01-02 15:04:05")
			if j.LastStatus == "error" {
				u.kv("  最近结果", fmt.Sprintf("%s  失败：%s", when, j.LastError))
			} else {
				u.kv("  最近结果", fmt.Sprintf("%s  读取 %d 行，新增 %d，跳过 %d", when, j.LastSeen, j.LastInserted, j.LastSkipped))
			}
		} else {
			u.kv("  最近结果", "尚未同步")
		}
		if j.LastSchemaNote != "" {
			u.kv("  结构变化", j.LastSchemaNote)
		}
	}
	return nil
}

func filepathDBShort(dbPath, defaultDB string) string {
	if strings.TrimSpace(dbPath) == "" {
		return "~/.wbmux/data/dashboard.db"
	}
	return dbPath
}

func cmdDataSync(u *ui, targets []string, all, jsonOut bool) error {
	if !all && len(targets) == 0 {
		return fmt.Errorf("请指定任务（ID、名称或表名），或加 --all 同步全部任务")
	}
	var jobs []dataimport.Job
	if all {
		st, err := dataimport.LoadJobs()
		if err != nil {
			return err
		}
		dataimport.SortJobs(st.Jobs)
		jobs = st.Jobs
		if len(jobs) == 0 {
			return fmt.Errorf("还没有数据导入任务")
		}
	} else {
		seen := map[string]bool{}
		for _, t := range targets {
			j, ok, err := dataimport.FindJob(t)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("找不到任务 %q", t)
			}
			if !seen[j.ID] {
				seen[j.ID] = true
				jobs = append(jobs, j)
			}
		}
	}

	probe := variant.DefaultProbe()
	var results []dataimport.SyncResult
	var errs []error
	if !jsonOut {
		u.title("数据同步")
	}
	for _, j := range jobs {
		res, err := dataimport.SyncJob(probe, j)
		if err != nil {
			errs = append(errs, fmt.Errorf("任务「%s」失败：%w", j.Name, err))
			if !jsonOut {
				u.fail(fmt.Sprintf("任务「%s」失败：%v", j.Name, err))
			}
			continue
		}
		results = append(results, res)
		if !jsonOut {
			u.ok(fmt.Sprintf("「%s」→ %s：读取 %d 行，新增 %d，跳过重复 %d（%s）",
				j.Name, res.Table, res.Seen, res.Inserted, res.Skipped, compactDuration(res.Duration)))
			if res.Created {
				u.info("  已新建表 " + res.Table)
			}
			if res.Note != "" {
				u.warn("  结构变化：" + res.Note)
			}
		}
	}
	if jsonOut {
		if err := writeJSONTo(u, map[string]any{"results": results, "errors": errorStrings(errs)}); err != nil {
			return err
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if !jsonOut {
		u.blank()
		u.info("去重是幂等的：重复执行不会重复进库，可放心纳入定时任务")
	}
	return nil
}

func errorStrings(errs []error) []string {
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, e.Error())
	}
	return out
}

func compactDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return d.Round(10 * time.Millisecond).String()
}

// parseIntervalMinutes 解析 --every：纯整数按分钟；也可带 m / h（如 30m、2h）。
func parseIntervalMinutes(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("--every 不能为负数")
		}
		return n, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("--every 格式不对：%q（用分钟整数，或 30m、2h 这类写法）", s)
	}
	if d <= 0 {
		return 0, fmt.Errorf("--every 需要正的时间间隔")
	}
	mins := int(d / time.Minute)
	if mins <= 0 {
		return 0, fmt.Errorf("--every 最小 1 分钟")
	}
	return mins, nil
}
