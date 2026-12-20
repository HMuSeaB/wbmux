package growth

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
)

// GuardianAccount 是守护器巡检的一个账号（凭据 + 展示标签）。
type GuardianAccount struct {
	ID   string
	Name string
	Cred credential.Credential
}

// GuardianAccountStatus 单个账号的守护器巡检快照。
type GuardianAccountStatus struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name,omitempty"`
	State               string    `json:"state,omitempty"` // arrived, traveling, idle, error
	Action              string    `json:"action,omitempty"`
	ActionDetail        string    `json:"actionDetail,omitempty"`
	LastCheckAt         time.Time `json:"lastCheckAt,omitempty"`
	LastActionAt        time.Time `json:"lastActionAt,omitempty"`
	TotalHarvests       int       `json:"totalHarvests"`
	TotalHarvestCredits int64     `json:"totalHarvestCredits"`
	LastDailySweepDate  string    `json:"lastDailySweepDate,omitempty"`
	LastError           string    `json:"lastError,omitempty"`
}

// GuardianStatus 描述守护器的当前运行与收割统计。
type GuardianStatus struct {
	Running             bool                    `json:"running"`
	LastCheckAt         time.Time               `json:"lastCheckAt,omitempty"`
	NextCheckAt         time.Time               `json:"nextCheckAt,omitempty"`
	LastState           string                  `json:"lastState,omitempty"` // arrived, traveling, idle, unauthenticated, error, multi
	LastAction          string                  `json:"lastAction,omitempty"`
	LastActionDetail    string                  `json:"lastActionDetail,omitempty"`
	LastActionAt        time.Time               `json:"lastActionAt,omitempty"`
	TotalHarvests       int                     `json:"totalHarvests"`       // 累计自动收割次数（全部账号合计）
	TotalHarvestCredits int64                   `json:"totalHarvestCredits"` // 累计通过猫猫旅行收获的免费积分
	LastDailySweepDate  string                  `json:"lastDailySweepDate,omitempty"`
	LastError           string                  `json:"lastError,omitempty"`
	AccountCount        int                     `json:"accountCount,omitempty"`
	Accounts            []GuardianAccountStatus `json:"accounts,omitempty"`
}

// GuardianConfig 守护器启动配置。
type GuardianConfig struct {
	Endpoint       string
	CredGetter     func() (credential.Credential, error)
	AccountsGetter func() []GuardianAccount // 多账号守护：返回账号池里的全部国内账号；非空时优先于 CredGetter
	OnNote         func(level, text string) // 代理日志通知回调
	MinInterval    time.Duration            // 最小重试间隔，默认 30s
	MaxInterval    time.Duration            // 最大兜底间隔，默认 15m
	AutoDailySweep bool                     // 是否开启每日跨天自动全量扫荡日常任务（成功后才记日期）
	WakeCh         chan struct{}            // 手动立即唤醒通道
}

// TravelGuardian 是猫咪旅行后台巡检与全天候静默收割守护系统。
type TravelGuardian struct {
	mu            sync.RWMutex
	cfg           GuardianConfig
	client        *Client
	status        GuardianStatus
	wakeCh        chan struct{}
	acctStates    map[string]*GuardianAccountStatus
	sweepInFlight map[string]bool
}

// NewTravelGuardian 创建一个猫咪旅行后台守护器。
func NewTravelGuardian(cfg GuardianConfig) *TravelGuardian {
	if cfg.MinInterval <= 0 {
		cfg.MinInterval = 30 * time.Second
	}
	if cfg.MaxInterval <= 0 {
		cfg.MaxInterval = 15 * time.Minute
	}
	wake := cfg.WakeCh
	if wake == nil {
		wake = make(chan struct{}, 1)
	}
	return &TravelGuardian{
		cfg:    cfg,
		client: NewClient(cfg.Endpoint),
		status: GuardianStatus{
			Running: false,
		},
		wakeCh:        wake,
		acctStates:    make(map[string]*GuardianAccountStatus),
		sweepInFlight: make(map[string]bool),
	}
}

// GetStatus 获取守护器当前状态快照。
func (g *TravelGuardian) GetStatus() GuardianStatus {
	g.mu.RLock()
	defer g.mu.RUnlock()
	cp := g.status
	if len(g.status.Accounts) > 0 {
		cp.Accounts = append([]GuardianAccountStatus(nil), g.status.Accounts...)
	}
	return cp
}

// TriggerNow 立即唤醒守护器执行一次巡检。
func (g *TravelGuardian) TriggerNow() {
	select {
	case g.wakeCh <- struct{}{}:
	default:
	}
}

// Start 启动后台守护主循环，直到 ctx 被取消。
func (g *TravelGuardian) Start(ctx context.Context) {
	g.mu.Lock()
	g.status.Running = true
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		g.status.Running = false
		g.mu.Unlock()
	}()

	// 首次启动立即执行一次巡检
	nextWait := g.checkOnce(ctx)

	for {
		g.mu.Lock()
		g.status.NextCheckAt = time.Now().Add(nextWait)
		g.mu.Unlock()

		timer := time.NewTimer(nextWait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-g.wakeCh:
			timer.Stop()
			nextWait = g.checkOnce(ctx)
		case <-timer.C:
			nextWait = g.checkOnce(ctx)
		}
	}
}

func guardianAccountKey(acc GuardianAccount) string {
	if id := strings.TrimSpace(acc.ID); id != "" {
		return id
	}
	if name := strings.TrimSpace(acc.Name); name != "" {
		return name
	}
	return "default"
}

func guardianAccountName(acc GuardianAccount) string {
	if name := strings.TrimSpace(acc.Name); name != "" {
		return name
	}
	if id := strings.TrimSpace(acc.ID); id != "" {
		return id
	}
	return "当前账号"
}

// resolveAccounts 解析本轮要巡检的账号：优先多账号池，否则退回单账号通道。
func (g *TravelGuardian) resolveAccounts() []GuardianAccount {
	var out []GuardianAccount
	if g.cfg.AccountsGetter != nil {
		for _, a := range g.cfg.AccountsGetter() {
			if strings.TrimSpace(a.Cred.Token) == "" {
				continue
			}
			if strings.TrimSpace(a.ID) == "" {
				a.ID = guardianAccountKey(a)
			}
			out = append(out, a)
		}
	}
	if len(out) > 0 {
		return out
	}
	if g.cfg.CredGetter != nil {
		if cred, err := g.cfg.CredGetter(); err == nil && strings.TrimSpace(cred.Token) != "" {
			return []GuardianAccount{{ID: "default", Name: "当前账号", Cred: cred}}
		}
	}
	return nil
}

// guardianNotePrefix 返回带账号标注的日志前缀：单账号保持原文案，多账号标出账号名。
func guardianNotePrefix(acc GuardianAccount, multi bool, base string) string {
	if !multi {
		return base
	}
	return base + "「" + guardianAccountName(acc) + "」"
}

// checkOnce 执行单次巡检与自动决策。返回下次建议等待时长。
func (g *TravelGuardian) checkOnce(ctx context.Context) time.Duration {
	now := time.Now()
	g.mu.Lock()
	g.status.LastCheckAt = now
	g.mu.Unlock()

	accounts := g.resolveAccounts()
	if len(accounts) == 0 {
		g.mu.Lock()
		g.status.LastState = "unauthenticated"
		g.status.LastError = "暂未检测到国内有效登录凭证"
		g.status.AccountCount = 0
		g.status.Accounts = nil
		g.mu.Unlock()
		// 未登录时退避 5 分钟
		return 5 * time.Minute
	}
	multi := len(accounts) > 1
	today := now.Format("2006-01-02")

	minWait := g.cfg.MaxInterval
	states := make([]GuardianAccountStatus, 0, len(accounts))
	var totalHarvests int
	var totalCredits int64
	allSweptToday := true
	var lastErr string
	var lastAction, lastActionDetail string
	var lastActionAt time.Time
	allSameState := true
	firstState := ""

	for _, acc := range accounts {
		key := guardianAccountKey(acc)
		g.mu.Lock()
		var cur GuardianAccountStatus
		if prev := g.acctStates[key]; prev != nil {
			cur = *prev
		}
		g.mu.Unlock()

		cur.ID = acc.ID
		if cur.ID == "" {
			cur.ID = key
		}
		cur.Name = guardianAccountName(acc)
		cur.LastCheckAt = now

		// 每日跨天静默全量扫荡（按账号独立记日期）。这里只决定要不要跑，
		// 不预先标记：扫荡成功后才由 runDailySweep 落日期，失败保持未标记，
		// 下一轮巡检自动重试。in-flight 标记防止扫荡未结束时重复启动。
		doSweep := false
		if g.cfg.AutoDailySweep && cur.LastDailySweepDate != today {
			g.mu.Lock()
			if !g.sweepInFlight[key] {
				g.sweepInFlight[key] = true
				doSweep = true
			}
			g.mu.Unlock()
		}

		wait := g.checkAccount(&cur, acc, now, multi)

		g.mu.Lock()
		// 扫荡 goroutine 可能在本轮巡检期间已成功落日期，别被旧快照覆盖回去。
		if prev := g.acctStates[key]; prev != nil && prev.LastDailySweepDate > cur.LastDailySweepDate {
			cur.LastDailySweepDate = prev.LastDailySweepDate
		}
		cp := cur
		g.acctStates[key] = &cp
		g.mu.Unlock()

		if doSweep {
			go g.runDailySweep(acc, today, multi)
		}
		if cur.LastDailySweepDate != today {
			allSweptToday = false
		}

		totalHarvests += cur.TotalHarvests
		totalCredits += cur.TotalHarvestCredits
		if cur.LastError != "" {
			if multi {
				if lastErr != "" {
					lastErr += "；"
				}
				lastErr += cur.Name + "：" + cur.LastError
			} else {
				lastErr = cur.LastError
			}
		}
		state := cur.State
		if state == "" {
			state = "error"
		}
		if firstState == "" {
			firstState = state
		} else if state != firstState {
			allSameState = false
		}
		if !cur.LastActionAt.IsZero() && cur.LastActionAt.After(lastActionAt) {
			lastActionAt = cur.LastActionAt
			lastAction = cur.Action
			lastActionDetail = cur.ActionDetail
			if multi && lastActionDetail != "" {
				lastActionDetail = "「" + cur.Name + "」" + lastActionDetail
			}
		}
		if wait > 0 && wait < minWait {
			minWait = wait
		}
		states = append(states, cur)
	}
	if minWait < g.cfg.MinInterval {
		minWait = g.cfg.MinInterval
	}

	aggState := firstState
	if !allSameState {
		aggState = "multi"
	}

	g.mu.Lock()
	g.status.AccountCount = len(states)
	g.status.Accounts = states
	g.status.TotalHarvests = totalHarvests
	g.status.TotalHarvestCredits = totalCredits
	g.status.LastState = aggState
	g.status.LastError = lastErr
	if lastAction != "" {
		g.status.LastAction = lastAction
		g.status.LastActionAt = lastActionAt
		g.status.LastActionDetail = lastActionDetail
	}
	if g.cfg.AutoDailySweep && allSweptToday {
		g.status.LastDailySweepDate = today
	}

	g.mu.Unlock()

	return minWait
}

// checkAccount 对单个账号执行一次状态探测与自动打理，更新其快照并返回建议等待时长。
func (g *TravelGuardian) checkAccount(st *GuardianAccountStatus, acc GuardianAccount, now time.Time, multi bool) time.Duration {
	st.State = ""
	st.LastError = ""

	cred := acc.Cred
	travelSt, err := g.client.FetchTravelStatus(cred)
	if err != nil {
		st.State = "error"
		st.LastError = "获取猫咪旅行状态失败: " + err.Error()
		return g.cfg.MinInterval + jitterSeconds(10, 20)
	}

	st.State = travelSt.State

	switch travelSt.State {
	case "arrived":
		// 猫咪已到达，自动收割并再次派遣
		credit, claimErr := g.client.ClaimTravelReward(cred)
		if claimErr != nil {
			st.LastError = "自动领取猫咪旅行奖励失败: " + claimErr.Error()
			return g.cfg.MinInterval
		}

		st.TotalHarvests++
		st.TotalHarvestCredits += credit
		st.Action = "harvest"
		st.LastActionAt = time.Now()
		st.ActionDetail = fmt.Sprintf("收割 +%d 积分", credit)

		// 立即重新派出咖啡馆旅行
		newSt, departErr := g.client.DepartTravel(cred, 1)
		if departErr != nil {
			st.LastError = "自动再次派遣旅行失败: " + departErr.Error()
			st.ActionDetail = fmt.Sprintf("收割 +%d 积分，再次派遣失败", credit)
			if g.cfg.OnNote != nil {
				g.cfg.OnNote("bad", fmt.Sprintf("%s猫咪旅行归来，自动收割 +%d 积分，但再次派遣失败：%v",
					guardianNotePrefix(acc, multi, "🐱 [旅行守护者] "), credit, departErr))
			}
			return g.cfg.MinInterval + jitterSeconds(10, 20)
		}
		st.Action = "harvest_and_depart"
		locName := "咖啡馆"
		remSeconds := int64(1800)
		if newSt != nil {
			if newSt.Location != nil {
				locName = newSt.Location.Name
			}
			if newSt.ArriveAt > newSt.ServerNow {
				remSeconds = newSt.ArriveAt - newSt.ServerNow
			}
		}

		noteMsg := fmt.Sprintf("%s猫咪旅行归来，自动收割 +%d 积分！已再次启程奔赴「%s」~",
			guardianNotePrefix(acc, multi, "🐱 [旅行守护者] "), credit, locName)
		if g.cfg.OnNote != nil {
			g.cfg.OnNote("info", noteMsg)
		}

		wait := time.Duration(remSeconds)*time.Second + jitterSeconds(10, 30)
		if wait < g.cfg.MinInterval {
			wait = g.cfg.MinInterval
		}
		if wait > g.cfg.MaxInterval {
			wait = g.cfg.MaxInterval
		}
		return wait

	case "idle":
		// 猫咪闲置，自动派遣出发
		newSt, departErr := g.client.DepartTravel(cred, 1)
		if departErr != nil {
			st.LastError = "自动派遣旅行失败: " + departErr.Error()
			return g.cfg.MinInterval
		}

		locName := "咖啡馆"
		remSeconds := int64(1800)
		if newSt != nil {
			if newSt.Location != nil {
				locName = newSt.Location.Name
			}
			if newSt.ArriveAt > newSt.ServerNow {
				remSeconds = newSt.ArriveAt - newSt.ServerNow
			}
		}

		st.Action = "depart"
		st.LastActionAt = time.Now()
		st.ActionDetail = fmt.Sprintf("派遣前往 %s", locName)

		noteMsg := fmt.Sprintf("%s检测到猫咪闲置，已自动派遣启程前往「%s」旅行！",
			guardianNotePrefix(acc, multi, "🐱 [旅行守护者] "), locName)
		if g.cfg.OnNote != nil {
			g.cfg.OnNote("info", noteMsg)
		}

		wait := time.Duration(remSeconds)*time.Second + jitterSeconds(10, 30)
		if wait < g.cfg.MinInterval {
			wait = g.cfg.MinInterval
		}
		if wait > g.cfg.MaxInterval {
			wait = g.cfg.MaxInterval
		}
		return wait
	case "traveling":
		// 正在旅行中，计算剩余时间并休眠到站
		rem := travelSt.ArriveAt - travelSt.ServerNow
		if rem <= 0 {
			// 可能刚到达或服务端尚未翻转状态，短时间后再次探测
			return g.cfg.MinInterval + jitterSeconds(5, 15)
		}
		wait := time.Duration(rem)*time.Second + jitterSeconds(10, 30)
		if wait > g.cfg.MaxInterval {
			// 如果旅行时间很长，设为兜底保活检测
			wait = g.cfg.MaxInterval
		}
		return wait

	default:
		return g.cfg.MaxInterval
	}
}

// runDailySweep 执行每日跨天后台静默任务扫荡（按账号凭据）。
// 成功后才标记该账号今日已扫荡；失败只记错误、不落日期，
// 下一轮巡检会重新尝试。in-flight 标记在结束时清除。
func (g *TravelGuardian) runDailySweep(acc GuardianAccount, today string, multi bool) {
	key := guardianAccountKey(acc)
	defer func() {
		g.mu.Lock()
		delete(g.sweepInFlight, key)
		g.mu.Unlock()
	}()

	summary, err := g.client.SweepAll(acc.Cred)
	if err != nil {
		msg := "每日任务自动扫荡异常: " + err.Error()
		g.mu.Lock()
		if st, ok := g.acctStates[key]; ok && st != nil {
			st.LastError = msg
		}
		g.status.LastError = msg
		g.mu.Unlock()
		return
	}

	g.mu.Lock()
	if st, ok := g.acctStates[key]; ok && st != nil {
		st.LastDailySweepDate = today
	}
	allSwept := len(g.acctStates) > 0
	for _, st := range g.acctStates {
		if st == nil || st.LastDailySweepDate != today {
			allSwept = false
			break
		}
	}
	if allSwept {
		g.status.LastDailySweepDate = today
	}
	g.mu.Unlock()

	prefix := guardianNotePrefix(acc, multi, "🌅 [每日守护] ")
	var noteText string
	if summary.TotalCreditGranted > 0 || summary.TotalEnergyGranted > 0 {
		noteText = fmt.Sprintf("%s今日成长任务自动扫荡入账：达成 %d 项任务，获得 +%d 积分与 +%d 能量！",
			prefix, summary.TasksCompleted, summary.TotalCreditGranted, summary.TotalEnergyGranted)
	} else if summary.TasksSkipped > 0 {
		noteText = fmt.Sprintf("%s今日成长任务巡检完毕：此前已领 %d 项日常（当前无需重复领奖）。", prefix, summary.TasksSkipped)
	} else {
		noteText = prefix + "今日成长任务巡检完毕：当前账号已是最新状态。"
	}
	if summary.CompensationNotice != "" {
		noteText += fmt.Sprintf("（%s）", summary.CompensationNotice)
	}

	if g.cfg.OnNote != nil {
		g.cfg.OnNote("info", noteText)
	}
}

func (g *TravelGuardian) setError(errStr string) {
	g.mu.Lock()
	g.status.LastError = errStr
	g.status.LastState = "error"
	g.mu.Unlock()
}

// jitterSeconds 生成 [min, max] 范围内的安全伪随机秒数。
func jitterSeconds(min, max int) time.Duration {
	if max <= min {
		return time.Duration(min) * time.Second
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max-min+1)))
	if err != nil {
		return time.Duration(min) * time.Second
	}
	return time.Duration(min+int(n.Int64())) * time.Second
}
