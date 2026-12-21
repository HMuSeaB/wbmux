package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
)

// 国际端旧「模拟活跃」的落盘状态（每天只该跑一次，官方次日按日发放 +30 积分）。
//
// # 已退役（2026-12-21）
//
// 官方 2026-12-16 起下线了国际版每日活跃奖励，改用静态每日签到（见
// internal/checkin）。每日自动模拟任务与界面入口都已移除；这里的状态文件与
// 辅助函数仅为兼容保留的旧 HTTP 接口（internal/webui/intl_activity.go）继续
// 可用，新代码不要再依赖。
//
// 文件内容是日期（2006-01-02），比时间戳好查也好认。
// 所有状态文件统一在 intlSimMu 保护下读写，并通过同目录临时文件 + Sync + Rename 原子落盘。
const (
	intlSimDayFile         = "intl-sim-day"
	intlSimOffFile         = "intl-sim-off"
	intlSimAccountDaysFile = "intl-sim-account-days.json"
	intlSimRecordFile      = "intl-sim-last.json"
)

var (
	intlSimMu       sync.Mutex
	intlSimInFlight = map[string]chan struct{}{}
)

func intlSimDir() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return dir
}

func writeIntlSimAtomicLocked(dir, filename string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	target := filepath.Join(dir, filename)
	config.GuardRealWrite(target)
	f, err := os.CreateTemp(dir, ".intlsim-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func readIntlSimLastDayLocked(dir string) string {
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, intlSimDayFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readIntlSimAccountDaysLocked(dir string) map[string]string {
	if dir == "" {
		return map[string]string{}
	}
	b, err := os.ReadFile(filepath.Join(dir, intlSimAccountDaysFile))
	if err != nil {
		return map[string]string{}
	}
	var days map[string]string
	if json.Unmarshal(b, &days) != nil || days == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(days))
	for k, v := range days {
		out[k] = v
	}
	return out
}

// IntlSimLastDay 返回最近一次成功模拟活跃的日期；没有记录返回空串。
func IntlSimLastDay() string {
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	return readIntlSimLastDayLocked(intlSimDir())
}

// MarkIntlSimDay 记下今天已经跑过（原子落盘）。
func MarkIntlSimDay(day string) {
	dir := intlSimDir()
	if dir == "" || day == "" {
		return
	}
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	_ = writeIntlSimAtomicLocked(dir, intlSimDayFile, []byte(day))
}

// IntlSimDisabled 表示用户放了开关文件，要求停掉自动模拟。
func IntlSimDisabled() bool {
	dir := intlSimDir()
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, intlSimOffFile))
	return err == nil
}

// IntlSimStatus 是面板要展示的状态。
type IntlSimStatus struct {
	// LastDay 是最近成功日期（空串表示从未成功）。
	LastDay string `json:"lastDay,omitempty"`
	// Today 表示今天已经跑过。
	Today bool `json:"today"`
	// Auto 表示自动任务是否开启（放开关文件即关闭）。
	Auto bool `json:"auto"`
	// NextAt 是下一次自动尝试的时刻（今天已跑过则指向明天 08:00）。
	NextAt string `json:"nextAt,omitempty"`
}

// QueryIntlSimStatus 读出当前状态。只读，不发网络请求。
func QueryIntlSimStatus() IntlSimStatus {
	now := time.Now()
	last := IntlSimLastDay()
	today := last == now.Format("2006-01-02")
	eight := time.Date(now.Year(), now.Month(), now.Day(), 8, 0, 0, 0, now.Location())
	// 今天已经跑过 → 明天 8 点；还没跑且已过 8 点 → 本轮就会跑；
	// 还没跑但没到 8 点 → 今天 8 点。
	next := eight
	switch {
	case today:
		next = eight.Add(24 * time.Hour)
	case now.Before(eight):
		next = eight
	}
	return IntlSimStatus{
		LastDay: last,
		Today:   today,
		Auto:    !IntlSimDisabled(),
		NextAt:  next.Format("2006-01-02 15:04"),
	}
}

// IntlSimRecord 是最近一次成功模拟的摘要（只保留能展示的字段）。
type IntlSimRecord struct {
	At         string `json:"at"`         // 完成时刻，2006-01-02 15:04:05
	Model      string `json:"model"`      //
	DurationMs int64  `json:"durationMs"` //
	TTFTMs     int64  `json:"ttftMs"`     //
	Reply      string `json:"reply"`      // 模型回复原文
	ReportNote string `json:"reportNote"` // 事件上报结果说明
	CreditNote string `json:"creditNote"` // 积分发放说明
}

// SaveIntlSimRecord 原子写入最近一次结果。
func SaveIntlSimRecord(rec IntlSimRecord) {
	dir := intlSimDir()
	if dir == "" {
		return
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	_ = writeIntlSimAtomicLocked(dir, intlSimRecordFile, b)
}

// ReadIntlSimRecord 持锁读回最近一次结果；没有或损坏返回 nil。
func ReadIntlSimRecord() *IntlSimRecord {
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	dir := intlSimDir()
	if dir == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, intlSimRecordFile))
	if err != nil {
		return nil
	}
	var rec IntlSimRecord
	if json.Unmarshal(b, &rec) != nil {
		return nil
	}
	return &rec
}

// IntlSimAccountDays 持锁读回每个国际账号最近一次成功模拟活跃的日期
// （accountID -> 2006-01-02）。多国际账号各自独立记录，互不覆盖。
func IntlSimAccountDays() map[string]string {
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	return readIntlSimAccountDaysLocked(intlSimDir())
}

// IntlSimAccountDay 返回指定国际账号最近一次成功模拟活跃的日期；没有记录返回空串。
func IntlSimAccountDay(accountID string) string {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return ""
	}
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	return strings.TrimSpace(readIntlSimAccountDaysLocked(intlSimDir())[accountID])
}

// MarkIntlSimAccountDay 记下某个国际账号今天已经模拟过活跃（持锁原子写）。
func MarkIntlSimAccountDay(accountID, day string) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" || day == "" {
		return
	}
	dir := intlSimDir()
	if dir == "" {
		return
	}
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	days := readIntlSimAccountDaysLocked(dir)
	// 只保留今天的记录：跨天自动清空旧日期，避免文件无限增长。
	for k, v := range days {
		if v != day {
			delete(days, k)
		}
	}
	days[accountID] = day
	if b, err := json.MarshalIndent(days, "", "  "); err == nil {
		_ = writeIntlSimAtomicLocked(dir, intlSimAccountDaysFile, b)
	}
}

func intlSimKeys(accountID, uid string) []string {
	var keys []string
	if id := strings.TrimSpace(accountID); id != "" {
		keys = append(keys, "id:"+id)
	}
	if u := strings.TrimSpace(uid); u != "" {
		keys = append(keys, "uid:"+u)
	}
	if len(keys) == 0 {
		keys = []string{"active"}
	}
	return keys
}

// ReserveIntlSimAccount 为指定国际账号申请“模拟活跃”独占执行预留位：
//   - 若并发已有针对同一账号（按 accountID 或 UID 识别）的模拟在进行中，等待其结束后复查今日状态；
//   - 若等待后该账号今日已模拟成功，或 skipAlready=true 且原本今日已完成，直接返回 alreadyDone=true 且 release=nil，
//     彻底杜绝手动点击与后台定时任务撞车重复发起真实会话消耗额度；
//   - 拿到预留位时返回 alreadyDone=false 与非空 release 回调，调用方必须在 defer 中调用 release()。
func ReserveIntlSimAccount(accountID, uid, day string, skipAlready bool) (alreadyDone bool, release func()) {
	keys := intlSimKeys(accountID, uid)
	idClean := strings.TrimSpace(accountID)
	waited := false

	for {
		intlSimMu.Lock()
		var waitCh chan struct{}
		for _, k := range keys {
			if ch, busy := intlSimInFlight[k]; busy {
				waitCh = ch
				break
			}
		}
		if waitCh != nil {
			intlSimMu.Unlock()
			waited = true
			<-waitCh
			continue
		}

		// 若刚等待过并发跑完的同账号任务，无论调用方原本是否传 skipAlready，只要今日已成功落盘即视为已完成，避免撞车双发。
		if (skipAlready || waited) && day != "" {
			dir := intlSimDir()
			if idClean != "" {
				if strings.TrimSpace(readIntlSimAccountDaysLocked(dir)[idClean]) == day {
					intlSimMu.Unlock()
					return true, nil
				}
			} else if readIntlSimLastDayLocked(dir) == day {
				intlSimMu.Unlock()
				return true, nil
			}
		}

		ch := make(chan struct{})
		for _, k := range keys {
			intlSimInFlight[k] = ch
		}
		intlSimMu.Unlock()

		var once sync.Once
		return false, func() {
			once.Do(func() {
				intlSimMu.Lock()
				for _, k := range keys {
					if intlSimInFlight[k] == ch {
						delete(intlSimInFlight, k)
					}
				}
				close(ch)
				intlSimMu.Unlock()
			})
		}
	}
}
