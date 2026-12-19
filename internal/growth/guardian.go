package growth

import (
	"context"
	"crypto/rand"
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
	AutoDailySweep bool                     // 兼容旧配置；后台只读，此开关不会触发扫荡
	WakeCh         chan struct{}            // 手动立即唤醒通道
}

// TravelGuardian 是猫咪旅行后台巡检与全天候静默收割守护系统。
type TravelGuardian struct {
	mu         sync.RWMutex
	cfg        GuardianConfig
	client     *Client
	status     GuardianStatus
	wakeCh     chan struct{}
	acctStates map[string]*GuardianAccountStatus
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
		wakeCh:     wake,
		acctStates: make(map[string]*GuardianAccountStatus),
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

	minWait := g.cfg.MaxInterval
	states := make([]GuardianAccountStatus, 0, len(accounts))
	var totalHarvests int
	var totalCredits int64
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

		wait := g.checkAccount(&cur, acc, now, multi)

		g.mu.Lock()
		cp := cur
		g.acctStates[key] = &cp
		g.mu.Unlock()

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
	case "arrived", "idle":
		// Background checks are read-only. The user may act explicitly from the panel.
		return g.cfg.MaxInterval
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

func nonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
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
