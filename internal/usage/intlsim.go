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

// 国际端"模拟活跃"每天只该跑一次，官方次日按日发放 +30 积分。
//
// 记录放在这里而不是 cmd/wbmux：定时任务要写、面板要读，两边都得能拿到。
// 文件内容是日期（2006-01-02），比时间戳好查也好认。
const (
	intlSimDayFile         = "intl-sim-day"
	intlSimOffFile         = "intl-sim-off"
	intlSimAccountDaysFile = "intl-sim-account-days.json"
)

var intlSimMu sync.Mutex

func intlSimDir() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return dir
}

// IntlSimLastDay 返回最近一次成功模拟活跃的日期；没有记录返回空串。
func IntlSimLastDay() string {
	dir := intlSimDir()
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, intlSimDayFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// MarkIntlSimDay 记下今天已经跑过。
func MarkIntlSimDay(day string) {
	dir := intlSimDir()
	if dir == "" || day == "" {
		return
	}
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, intlSimDayFile), []byte(day), 0o644)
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

// intlSimRecordFile 存最近一次模拟活跃的结果，供面板回显。
//
// 结果卡之前只活在页面内存里，切个页就没了；用户想回看"上次调了什么模型、
// 报了哪些事件"就找不着。落盘后关掉客户端再打开也还在。
const intlSimRecordFile = "intl-sim-last.json"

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

// SaveIntlSimRecord 写入最近一次结果。
func SaveIntlSimRecord(rec IntlSimRecord) {
	dir := intlSimDir()
	if dir == "" {
		return
	}
	intlSimMu.Lock()
	defer intlSimMu.Unlock()
	_ = os.MkdirAll(dir, 0o755)
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, intlSimRecordFile), b, 0o644)
}

// ReadIntlSimRecord 读回最近一次结果；没有或损坏返回 nil。
func ReadIntlSimRecord() *IntlSimRecord {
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

// IntlSimAccountDays 读回每个国际账号最近一次成功模拟活跃的日期
// （accountID -> 2006-01-02）。多国际账号各自独立记录，互不覆盖。
func IntlSimAccountDays() map[string]string {
	dir := intlSimDir()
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
	return days
}

// IntlSimAccountDay 返回指定国际账号最近一次成功模拟活跃的日期；没有记录返回空串。
func IntlSimAccountDay(accountID string) string {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return ""
	}
	return strings.TrimSpace(IntlSimAccountDays()[accountID])
}

// MarkIntlSimAccountDay 记下某个国际账号今天已经模拟过活跃。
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
	days := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(dir, intlSimAccountDaysFile)); err == nil {
		if json.Unmarshal(b, &days) != nil || days == nil {
			days = map[string]string{}
		}
	}
	// 只保留今天的记录：跨天自动清空旧日期，避免文件无限增长。
	for k, v := range days {
		if v != day {
			delete(days, k)
		}
	}
	days[accountID] = day
	_ = os.MkdirAll(dir, 0o755)
	if b, err := json.MarshalIndent(days, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(dir, intlSimAccountDaysFile), b, 0o644)
	}
}
