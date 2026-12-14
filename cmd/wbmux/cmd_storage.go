package main

import (
	"fmt"
	"os"
	"strconv"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/sessions"
	"github.com/HMuSeaB/wbmux/internal/storage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// cmdStorage 是"客户端缓存清理"的命令行入口。
//
// 面板里已经有一整套（/api/storage/*），这里只补面板没覆盖的那一类：
// logs/sandbox 的命令审计日志。它按天目录整块回收、默认永久删除，
// 判据与面板的"逐文件进回收站"不同，所以单独一条子命令，而不是往
// prune 里塞一个开关——两种语义混在一个 --yes 后面，迟早会误删。
func cmdStorage(args []string) error {
	sub := ""
	rest := args
	if len(args) > 0 {
		sub, rest = args[0], args[1:]
	}
	switch sub {
	case "sandbox":
		return cmdStorageSandbox(rest)
	case "", "help", "-h", "--help":
		printStorageHelp(newUI(os.Stdout))
		return nil
	}
	return fmt.Errorf("未知的 storage 子命令 %q，试试 `wbmux storage sandbox --help`", sub)
}

func printStorageHelp(u *ui) {
	fmt.Fprint(u.w, `用法: wbmux storage sandbox [选项]

盘点并清理客户端的命令审计日志（<数据目录>\logs\sandbox\<YYYYMMDD>\）。

这类日志每行一条命令决策，带着完整 argv 与路径：
  · 单文件没有上限（实测单文件可到 74MB），重的一天能写 140MB+
  · 按天目录组织，客户端自己只滚动 7 天
  · 今天那一天客户端正在写，本命令永不触碰

默认是预演；加 --yes 才执行。默认永久删除（不进回收站），
--trash 可改成进回收站——但那会在 C 盘再占一份同样体积。

选项:
  --retain <天数>   保留最近几天（默认 7）
  --yes             确认执行（不加只打印计划）
  --trash           改走回收站（默认为永久删除）
  --host <cn|intl>  用哪一套安装的数据目录
  --exe <路径>      直接指定宿主主程序
  --color <模式>    auto（默认）/ always / never
  -h, --help        打印本帮助
`)
}

func cmdStorageSandbox(args []string) error {
	f := newFlags()
	c := addCommon(f)
	f.Alias("h", "help")
	retain := f.String("retain", "7")
	yes := f.Bool("yes", false)
	trash := f.Bool("trash", false)
	help := f.Bool("help", false)

	if err := f.Parse(args); err != nil {
		return err
	}
	u, err := newUIWith(c)
	if err != nil {
		return err
	}
	if *help {
		printStorageHelp(u)
		return nil
	}

	retainDays, err := strconv.Atoi(*retain)
	if err != nil || retainDays <= 0 {
		return fmt.Errorf("--retain 要正整数，收到 %q", *retain)
	}

	root, err := storageDataRoot(*c.host, *c.exe)
	if err != nil {
		return err
	}

	rep := storage.ScanSandbox(root, retainDays)
	u.title("wbmux storage sandbox —— 命令审计日志")
	u.blank()
	u.kv("目录", rep.Root)
	u.kv("保留", fmt.Sprintf("%d 天（今天 %s 永不清理）", rep.RetainDays, rep.Today))
	u.kv("合计", fmt.Sprintf("%s / %d 个文件", humanMB(rep.TotalBytes), rep.TotalFiles))
	if rep.BiggestBytes > 0 {
		u.kv("最大单文件", fmt.Sprintf("%s  %s", humanMB(rep.BiggestBytes), rep.BiggestFile))
	}
	if len(rep.Days) == 0 {
		u.blank()
		u.info("没有天目录，无需处理。")
		return nil
	}

	u.blank()
	u.section("按天")
	for _, d := range rep.Days {
		state := "可回收"
		switch {
		case d.InUse && d.Day == rep.Today:
			state = "在用（今天）"
		case d.InUse:
			state = "不清理（非日期目录）"
		case !d.Reclaimable:
			state = "保留期内"
		}
		u.bullet(fmt.Sprintf("%s  %8s  %4d 个文件  %s", d.Day, humanMB(d.Bytes), d.Files, state))
	}

	plan, err := storage.PlanSandboxPrune(root, retainDays)
	if err != nil {
		return err
	}
	u.blank()
	mode := "永久删除（不进回收站）"
	if *trash {
		mode = "移入回收站（C 盘会再占一份同样体积）"
	}
	u.kv("计划", fmt.Sprintf("%d 个天目录 / %s，方式：%s", len(plan.Items), humanMB(plan.Bytes), mode))

	if len(plan.Items) == 0 {
		u.info("没有到期的天目录，什么都不用做。")
		return nil
	}
	if !*yes {
		u.blank()
		u.warn("这是预演。确认无误后加 --yes 执行。")
		return nil
	}

	var res storage.Result
	if *trash {
		res = storage.Execute(plan, sessions.MoveToTrash)
	} else {
		res = storage.Execute(plan, storage.RemoveAll)
	}
	u.blank()
	u.ok(fmt.Sprintf("已清理 %d 个天目录 / %s", res.Trashed, humanMB(res.TrashedBytes)))
	if res.Failed > 0 {
		u.warn(fmt.Sprintf("%d 个目录没删干净（可能正被占用）：", res.Failed))
		for _, e := range res.Errors {
			u.bullet(e)
		}
	}
	return nil
}

// storageDataRoot 解析某一档位安装的数据目录。
//
// 不写死 ~/.workbuddy：国内/国际两套安装的目录不同，macOS 也不是这个路径。
func storageDataRoot(hostFlag, exeFlag string) (string, error) {
	cfg, err := config.Load()
	if err != nil {
		return "", err
	}
	if exeFlag == "" {
		exeFlag = cfg.HostExe
	}
	if hostFlag == "" {
		hostFlag = cfg.HostVariant
	}
	id := variant.CN
	if hostFlag != "" {
		id, err = variant.Parse(hostFlag)
		if err != nil {
			return "", err
		}
	}
	probe := variant.DefaultProbe()
	inst := probe.Detect(id, exeFlag)
	root := inst.DataDir
	if root == "" {
		root = probe.DataDir(id)
	}
	if root == "" {
		return "", fmt.Errorf("没找到%s的数据目录，用 --host 或 --exe 指定", id)
	}
	return root, nil
}

// humanMB 把字节数压成便于扫读的 MB/GB。
func humanMB(n int64) string {
	const mb = 1024 * 1024
	if n >= 1024*mb {
		return fmt.Sprintf("%.2f GB", float64(n)/(1024*mb))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/mb)
}
