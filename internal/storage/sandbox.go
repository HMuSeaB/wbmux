package storage

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// 沙箱审计日志（logs/sandbox/<YYYYMMDD>/）。
//
// # 为什么单独一类，不混在 logs
//
// logs 的判据是"单文件 mtime 够老"，而沙箱日志按**天目录**组织：一天能写到
// 142MB（2026-12-11 实测），单个文件没有上限（2026-12-13 有 74MB 的单文件），
// 但 mtime 永远是当天。于是一个"昨天写了 142MB"的目录在 14 天判据下被算成
// "可回收 0 B"，用户看着占用却不明白为什么清不掉（2026-12-14 的实际困惑）。
//
// 按天目录整目录回收，判据是"这一天离今天有多远"，与客户端自己的 7 天滚动一致。
//
// # 为什么今天那一天永远不动
//
// 沙箱中心正在往里写（sandbox_center_<pid>_<seq>.log 持有句柄）。删它轻则
// 日志句柄悬空，重则影响正在跑的命令判定，所以 InUse 的一天在 Scan 里就不算
// 可回收，Plan 里也不会出现。
//
// # 为什么永久删除而不进回收站
//
// 这一类是**命令审计日志**：每行一条 decide_command，带着完整 argv 与路径。
// 它的价值只有排障那几天，恢复价值为零；而进回收站会在 C 盘再占一份同样的
// 体积（用户实测回收站因此涨到 8GB，反而更要命）。所以默认 os.RemoveAll，
// 调用方要进回收站可以自己传 sessions.MoveToTrash。
const SandboxRetentionDays = 7

// SandboxDay 是一天审计日志的占用。Reclaimable 由"天"决定，不看文件 mtime。
type SandboxDay struct {
	Day         string `json:"day"`
	Path        string `json:"path"`
	Bytes       int64  `json:"bytes"`
	Files       int    `json:"files"`
	InUse       bool   `json:"inUse"`
	Reclaimable bool   `json:"reclaimable"`
}

// SandboxReport 是一次沙箱日志盘点，只读。
type SandboxReport struct {
	Root       string       `json:"root"`
	RetainDays int          `json:"retainDays"`
	Today      string       `json:"today"`
	Days       []SandboxDay `json:"days"`
	// Total/Biggest 一起解释"为什么一天能占 142MB"：总量之外还要看见
	// 单个文件能长到多大——没有单文件上限才是根因。
	TotalBytes       int64  `json:"totalBytes"`
	TotalFiles       int    `json:"totalFiles"`
	ReclaimableBytes int64  `json:"reclaimableBytes"`
	ReclaimableFiles int    `json:"reclaimableFiles"`
	BiggestFile      string `json:"biggestFile"`
	BiggestBytes     int64  `json:"biggestBytes"`
}

// SandboxDir 返回审计日志根目录。
func SandboxDir(root string) string {
	return filepath.Join(root, "logs", "sandbox")
}

// ScanSandbox 盘点 logs/sandbox 下的天目录。只读。
//
// 目录名必须是 8 位日期，其他一律跳过（比如 dumps/）：看不懂的东西不参与
// 清理，免得把客户端将来新增的子目录当垃圾删掉。
func ScanSandbox(root string, retainDays int) SandboxReport {
	if retainDays <= 0 {
		retainDays = SandboxRetentionDays
	}
	now := time.Now()
	today := now.Format("20060102")
	cutoff := now.AddDate(0, 0, -retainDays)
	rep := SandboxReport{
		Root:       SandboxDir(root),
		RetainDays: retainDays,
		Today:      today,
	}
	entries, err := os.ReadDir(rep.Root)
	if err != nil {
		return rep
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		day := e.Name()
		dir := filepath.Join(rep.Root, day)
		var bytes int64
		files := 0
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			bytes += info.Size()
			files++
			if info.Size() > rep.BiggestBytes {
				rep.BiggestBytes = info.Size()
				rep.BiggestFile = p
			}
			return nil
		})
		parsed, perr := time.ParseInLocation("20060102", day, time.Local)
		// 非日期目录（如 dumps/）也照实计入总量，否则界面上会"看不见"这部分
		// 占用；但它的语义未知，一律当"在用地"处理，永不进可回收。
		named := perr == nil
		inUse := !named || day == today
		rep.Days = append(rep.Days, SandboxDay{
			Day:         day,
			Path:        dir,
			Bytes:       bytes,
			Files:       files,
			InUse:       inUse,
			Reclaimable: named && !inUse && parsed.Before(cutoff),
		})
		rep.TotalBytes += bytes
		rep.TotalFiles += files
		if named && !inUse && parsed.Before(cutoff) {
			rep.ReclaimableBytes += bytes
			rep.ReclaimableFiles += files
		}
	}
	// 新日期在前：用户关心的是"最近几天写了多少"。
	sort.SliceStable(rep.Days, func(i, j int) bool { return rep.Days[i].Day > rep.Days[j].Day })
	return rep
}

// PlanSandboxPrune 按天目录算清理计划（整目录一条，不逐文件）。
//
// 整目录而不是逐文件：一天动辄几百个文件，逐条移回收站/删除是几百次系统
// 调用；而这一类的语义本来就是"这一天不要了"，目录粒度更贴近事实。
func PlanSandboxPrune(root string, retainDays int) (Plan, error) {
	rep := ScanSandbox(root, retainDays)
	plan := Plan{Opts: Options{Days: retainDays}.Fill()}
	for _, d := range rep.Days {
		if !d.Reclaimable {
			continue
		}
		plan.add(Item{Path: d.Path, Kind: KindSandboxLogs, Bytes: d.Bytes, Files: d.Files, Dir: true})
	}
	return plan, nil
}

// RemoveAll 是"永久删除"执行器，交给 Execute / ExecuteBatched 用。
//
// 单独包一层而不是让调用方直接传 os.RemoveAll：语义在调用点一眼能看出
// "这里不是回收站"，评审时不会被当成手滑。
func RemoveAll(path string) error {
	return os.RemoveAll(path)
}
