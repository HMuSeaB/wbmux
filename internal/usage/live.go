package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/netroute"
	"github.com/HMuSeaB/wbmux/internal/telemetry"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// netrouteClient 是访问官方接口用的客户端（10s 超时）。
//
// 单独包一层而不是每次 new：Transport 要复用连接池，否则面板每刷新一次
// 都重新 TCP+TLS 握手；同时它能跟着 netroute 的探测结果自动换出口。
func netrouteClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: netroute.Transport()}
}

// ---------- 实时账号数据（官方接口，只读） ----------
//
// 用户要求把客户端选择器里那些"好用的东西"（实时倍率、限时免费活动、
// 积分余量）内嵌进 wbmux 界面。数据源与鉴权方式全部来自对客户端/第三方
// 切换器的实测（2026-09-26，changexbc_workbuddy-switch 的 auth_file.rs /
// credits.rs + 本机 app.asar 逆向）：
//
//   - 凭证：%LOCALAPPDATA%/CodeBuddyExtension/Data/Public/auth/
//     workbuddy-desktop.info（国内）/ workbuddy-desktop-ai.info（国际），
//     根下 auth.accessToken + account.uid。**取凭据一律走 internal/credential**，
//     它会顺带处理国内侧的加密信封（2026-09-29 起）。
//   - 请求：Authorization: Bearer <accessToken> + X-User-Id: <uid>。
//   - 端点：GET  {endpoint}/v3/config —— 实时产品配置
//     （models[].credits 倍率、modelPromotions 限时免费活动）；
//     POST {endpoint}/billing/meter/get-user-resource-summary —— 积分包余量。
//
// **本包只发只读请求**。签到（daily-checkin 等改状态的操作）刻意不在这里，
// 见 internal/checkin —— 混在一起的话，一个"刷新面板"的动作就可能把状态改了。

// LiveContextWindow 描述官方接口返回的上下文阶梯配置。
type LiveContextWindow struct {
	DefaultLength    int   `json:"defaultLength"`
	SupportedLengths []int `json:"supportedLengths"`
}

// LiveModel 是官方接口返回的实时模型条目。
type LiveModel struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Rate    float64 `json:"rate"`
	RateRaw string  `json:"rateRaw"`
	// Desc 是官方的中文描述（没有就退英文），界面照客户端样式展示。
	Desc string `json:"desc"`
	// Ctx 是上下文窗口长度（maxInputTokens，token 数）。
	Ctx int `json:"ctx"`
	// MaxOutput 是单次回复上限（maxOutputTokens）。注入国内客户端时要用：
	// 缺了它客户端只能按默认值估，会出现"明明能放 1M 却提前压缩上下文"。
	MaxOutput int `json:"maxOutput,omitempty"`
	// ContextWindow 是官方配置中的分段阶梯（如 [300000, 1000000]）。
	ContextWindow *LiveContextWindow `json:"contextWindow,omitempty"`
	// Tools / Images 是官方的能力开关（supportsToolCall / supportsImages）。
	// 注入国内客户端时必须如实带上：客户端按 supportsToolCall 决定要不要
	// 在请求体里带 tools，写 false 就等于把模型的工具能力关掉。
	Tools  bool `json:"tools"`
	Images bool `json:"images"`
	// SupportsReasoning / OnlyReasoning / Reasoning 是官方 /v3/config 里的
	// 思考能力配置（supportsReasoning / onlyReasoning / reasoning 对象）。
	//
	// 注入客户端条目时必须原样带上：客户端 configureThinkingSettings()
	// 见到 supportsReasoning=false 会直接删掉 modelSettings.reasoning，
	// 请求体里既没有 reasoning_effort 也没有 reasoning_summary；推理模型
	// 于是跑在非思考模式，只会一轮轮机械调工具、做完也不停。2026-12-18
	// 实测：注入条目 63 轮 Bash 循环且 reasoning_tokens 全为 0，原生模型
	// 同任务 69 轮均有思考 token 并正常收敛；补上 reasoning_effort/
	// reasoning_summary 后本机网关返回 reasoning_content 与 reasoning_tokens。
	SupportsReasoning bool            `json:"supportsReasoning"`
	OnlyReasoning     bool            `json:"onlyReasoning,omitempty"`
	Reasoning         json.RawMessage `json:"reasoning,omitempty"`
	// FreeNow 表示该模型当前被"限时免费"活动覆盖（折扣因子为 0 且在有效期内）。
	FreeNow bool `json:"freeNow"`
	// FreeLabel 是活动徽章原文（"Free now" / "限时免费"），界面照抄不翻译。
	FreeLabel string `json:"freeLabel,omitempty"`
	// TierBadge 是官方给的档位徽章（如 "Pro Only"）。空表示不限档位。
	//
	// 官方在 /v3/config 的 modelTiers 里把"要更高订阅才能用"的模型单独列了出来，
	// 并给了 requiredUserType + badge。**这些模型不能当普通付费模型注入**：
	// 清单里有、倍率也正常，但真发请求会被上游以
	// "当前账号类型暂不支持该模型"（HTTP 400）顶回来，用户只会看到一句
	// 莫名其妙的失败（2026-10-26 实测：gpt-6.1-sol / gpt-6-sol）。
	TierBadge string `json:"tierBadge,omitempty"`
	// TierHint 是档位锁定时的原文说明（"模型仅面向 Pro 用户开放。"），
	// 界面直接展示，别自己编理由。
	TierHint string `json:"tierHint,omitempty"`
	// Locked 表示该模型需要更高档位，当前账号不可调用。
	Locked bool `json:"locked,omitempty"`
}

// LivePromo 是一条限时优惠活动。
type LivePromo struct {
	Label      string   `json:"label"`
	Color      string   `json:"color"`
	ModelIDs   []string `json:"modelIds"`
	ValidFrom  string   `json:"validFrom"`
	ValidUntil string   `json:"validUntil"`
	TextZh     string   `json:"textZh"`
}

// LivePackage 是一个积分包的周期用量。
type LivePackage struct {
	Code           string  `json:"code"`
	Name           string  `json:"name,omitempty"` // 官方真实包名（如 Bonus Pack、Free Plan Subscription）
	Unit           string  `json:"unit"`
	Total          float64 `json:"total"`
	Remain         float64 `json:"remain"`
	Used           float64 `json:"used"`
	Kind           string  `json:"kind,omitempty"`           // subscription | bonus
	KindZh         string  `json:"kindZh,omitempty"`         // 月度订阅基础包 | 活动/赠送加量包
	ExpiryRuleZh   string  `json:"expiryRuleZh,omitempty"`   // 每月 1 日重置 | 发放起 30 天有效（到期清零）
	DeductPriority int     `json:"deductPriority,omitempty"` // 扣减优先级：1 为最优先
	ExpiresAtMs    int64   `json:"expiresAtMs,omitempty"`    // 失效/重置时刻时间戳（毫秒）
	CycleStartTime string  `json:"cycleStartTime,omitempty"` // 官方周期开始时间（如 2026-09-27 03:33:48）
	CycleEndTime   string  `json:"cycleEndTime,omitempty"`   // 官方绝对真实到期时间（如 2026-10-27 03:33:47）
}

// LiveAccount 是一侧的实时账号数据。OK 为 false 时 Err 说明原因
// （最常见：该侧没登录，或客户端装的位置没探测到）。
type LiveAccount struct {
	Stale    bool          `json:"stale,omitempty"`
	OK       bool          `json:"ok"`
	Err      string        `json:"err,omitempty"`
	Models   []LiveModel   `json:"models"`
	Promos   []LivePromo   `json:"promos"`
	Packages []LivePackage `json:"packages"`
	// Nickname 是登录昵称。信封侧解不出来，为空；界面退回显示 UID 前缀。
	Nickname string `json:"nickname,omitempty"`
	// UID 是账号标识，界面只展示前 8 位。
	UID string `json:"uid,omitempty"`
	// CredKind 是凭据形态，取值见 credKindOf：plaintext=明文、
	// unsealed=信封但已借客户端解开、envelope=信封且没解开。
	//
	// 用户问"国内版到底行不行"时，这一个字段就是答案的界面化。
	CredKind string `json:"credKind,omitempty"`
	// UnsealedBy 是解开信封时借用的客户端主程序，供界面如实说明
	// "数据是从哪来的"。为空表示没走解密。
	UnsealedBy string `json:"unsealedBy,omitempty"`
	// HasRefreshToken 表示当前活跃凭据是否支持长效自动无感保鲜。
	HasRefreshToken bool `json:"hasRefreshToken,omitempty"`
	// ExpiresAt 是当前 AccessToken 的到期毫秒时间戳。
	ExpiresAt int64 `json:"expiresAt,omitempty"`
	// ModelCapsVersion 标记这份快照里的模型清单是否包含思考能力字段
	// （supportsReasoning / onlyReasoning / reasoning）。旧版本落盘的
	// live_accounts.json 没有这些字段，读到时必须同步重拉一次，否则
	// 注入时会把 supportsReasoning 写成 false（见 LiveModel 注释）。
	ModelCapsVersion int `json:"modelCapsVersion,omitempty"`
}

// liveModelCapsVersion 是当前模型能力字段的版本号，改动 LiveModel 的
// 思考能力解析时跟着加一，旧磁盘快照就会在 LiveAccounts 里触发同步刷新。
const liveModelCapsVersion = 1

// liveEndpoint 与两侧产品配置的 endpoint 字段一致（产品身份字段，不改）。
var liveEndpoint = map[variant.ID]string{
	variant.CN:   "https://www.workbuddy.cn",
	variant.Intl: "https://www.workbuddy.ai",
}

// credKindOf 把凭据形态压成一个界面能直接用的取值。
//
// "信封且没解开"与"信封但解开了"必须分开报：前者的对策是去装/修客户端，
// 后者是正常可用状态。含糊地都说成"信封"会让用户以为功能没生效。
func credKindOf(c credential.Credential) string {
	switch {
	case c.Unsealed:
		return "unsealed"
	case c.Sealed:
		return "envelope"
	default:
		return "plaintext"
	}
}

// readCredential 取一侧可用的明文凭据。
//
// 这里只是把 credential 包接进来，不自己再写一遍解析：凭据文件的布局与
// 信封的解法都由它对客户端负责，两处各写一份迟早分叉。
func readCredential(probe *variant.Probe, id variant.ID) (credential.Credential, error) {
	return credential.Resolve(probe, id)
}

// ProxyCredentials 是本地 API 代理层需要的最小凭据集（token+uid）。
type ProxyCredentials struct {
	Token string
	UID   string
}

// IntlProxyCredentials 读国际侧凭据（代理层用）。
func IntlProxyCredentials(probe *variant.Probe) (ProxyCredentials, error) {
	c, err := readCredential(probe, variant.Intl)
	if err != nil {
		return ProxyCredentials{}, err
	}
	if c.Token == "" {
		return ProxyCredentials{}, fmt.Errorf("accessToken 为空")
	}
	return ProxyCredentials{Token: c.Token, UID: c.UID}, nil
}

// CNProxyCredentials 读国内侧凭据（代理层用，支持解密信封）。
func CNProxyCredentials(probe *variant.Probe) (ProxyCredentials, error) {
	c, err := readCredential(probe, variant.CN)
	if err != nil {
		return ProxyCredentials{}, err
	}
	if c.Token == "" {
		return ProxyCredentials{}, fmt.Errorf("国内侧 accessToken 为空")
	}
	return ProxyCredentials{Token: c.Token, UID: c.UID}, nil
}

// IntlEndpoint 返回国际后端地址（与产品配置 endpoint 一致）。
func IntlEndpoint() string { return liveEndpoint[variant.Intl] }

// CNEndpoint 返回国内后端地址（与产品配置 endpoint 一致）。
func CNEndpoint() string { return liveEndpoint[variant.CN] }

// IntlCommonHeaders 国际官方接口通用附加头（X-Product / User-Agent）。
func IntlCommonHeaders() map[string]string { return liveCommonHeaders(variant.Intl) }

// CNCommonHeaders 国内官方接口通用附加头（X-Product / User-Agent）。
func CNCommonHeaders() map[string]string { return liveCommonHeaders(variant.CN) }

// liveCacheTTL 内的重复请求直接用缓存：面板每点一次就打一轮官方接口，
// 没必要；提升至 5 分钟安全长缓存，防范高频查询导致的风控限流或封禁。
const liveCacheTTL = 5 * time.Minute

var liveCache = struct {
	sync.Mutex
	data map[variant.ID]*LiveAccount
	at   map[variant.ID]time.Time
}{data: map[variant.ID]*LiveAccount{}, at: map[variant.ID]time.Time{}}

const liveAccountsFileName = "live_accounts.json"

var (
	liveCacheInited sync.Once
	liveFetching    sync.Map // 防并发重复后台拉取
)

func loadLiveCacheDisk() {
	dir, err := config.Dir()
	if err != nil {
		return
	}
	f, err := os.Open(filepath.Join(dir, liveAccountsFileName))
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	var diskData map[string]*LiveAccount
	if err := json.NewDecoder(f).Decode(&diskData); err == nil {
		for k, v := range diskData {
			id := variant.ID(k)
			if id == variant.CN || id == variant.Intl {
				liveCache.data[id] = v
			}
		}
	}
}

func saveLiveCacheDisk() {
	if config.InTestBinary() {
		return
	}
	dir, err := config.Dir()
	if err != nil {
		return
	}
	_ = os.MkdirAll(dir, 0700)
	targetPath := filepath.Join(dir, liveAccountsFileName)
	config.GuardRealWrite(targetPath)

	raw, err := json.Marshal(liveCache.data)
	if err != nil {
		return
	}
	_ = os.WriteFile(targetPath, raw, 0600)
}

// LiveAccounts 拉取两侧实时账号数据（带磁盘快照与 SWR 缓存）。
//
// 核心原则：用户首屏绝对不能被海外网络 I/O 阻塞。
// 只要内存或磁盘有快照数据（哪怕过期），立即 0 毫秒秒回已有数据；
// 若缓存已过期，在后台异步静默刷新并更新磁盘，彻底消除白屏与等待感。
func LiveAccounts(probe *variant.Probe) map[string]*LiveAccount {
	liveCacheInited.Do(func() {
		liveCache.Lock()
		loadLiveCacheDisk()
		liveCache.Unlock()
	})

	out := map[string]*LiveAccount{}
	var needSyncFetch []variant.ID
	var needAsyncFetch []variant.ID

	liveCache.Lock()
	for _, id := range []variant.ID{variant.CN, variant.Intl} {
		acc, hasData := liveCache.data[id]
		at, hasAt := liveCache.at[id]
		if hasData && acc != nil {
			snapshot := *acc
			snapshot.Stale = !hasAt || time.Since(at) >= liveCacheTTL || acc.ModelCapsVersion < liveModelCapsVersion
			out[string(id)] = &snapshot
			if acc.ModelCapsVersion < liveModelCapsVersion {
				// 旧磁盘快照没有思考能力字段，不能直接拿去注入：
				// 同步重拉一次，让 supportsReasoning/reasoning 落地。
				needSyncFetch = append(needSyncFetch, id)
				continue
			}
			if !hasAt || time.Since(at) >= liveCacheTTL {
				needAsyncFetch = append(needAsyncFetch, id)
			}
		} else {
			needSyncFetch = append(needSyncFetch, id)
		}
	}
	liveCache.Unlock()

	// 1. 已有快照但过期的部分：后台异步静默刷新，不卡住当前返回
	for _, id := range needAsyncFetch {
		if _, loading := liveFetching.LoadOrStore(id, true); !loading {
			go func(targetID variant.ID) {
				defer liveFetching.Delete(targetID)
				acc := fetchLiveAccount(probe, targetID)
				liveCache.Lock()
				if old := liveCache.data[targetID]; old != nil && old.OK && !acc.OK {
					// 刷新失败：保留上次成功快照，别把已有数据抹成错误态。
					// 也不更新 at，下一轮请求会再试（等价于 SWR 重试）。
					liveCache.Unlock()
					return
				}
				liveCache.data[targetID] = acc
				liveCache.at[targetID] = time.Now()
				saveLiveCacheDisk()
				liveCache.Unlock()
			}(id)
		}
	}

	// 2. 彻底没有快照的冷启动档位：才进行同步拉取
	if len(needSyncFetch) == 0 {
		return out
	}

	type fetchResult struct {
		id  variant.ID
		acc *LiveAccount
	}
	resChan := make(chan fetchResult, len(needSyncFetch))
	var wg sync.WaitGroup

	for _, id := range needSyncFetch {
		wg.Add(1)
		go func(targetID variant.ID) {
			defer wg.Done()
			acc := fetchLiveAccount(probe, targetID)
			resChan <- fetchResult{id: targetID, acc: acc}
		}(id)
	}

	wg.Wait()
	close(resChan)

	liveCache.Lock()
	now := time.Now()
	for r := range resChan {
		if old, ok := liveCache.data[r.id]; ok && old != nil && old.OK && !r.acc.OK {
			// 刷新失败：保留旧快照，别把已有数据抹成错误态。
			if _, exists := out[string(r.id)]; !exists {
				snapshot := *old
				snapshot.Stale = true
				out[string(r.id)] = &snapshot
			}
			continue
		}
		liveCache.data[r.id] = r.acc
		liveCache.at[r.id] = now
		out[string(r.id)] = r.acc
	}
	saveLiveCacheDisk()
	liveCache.Unlock()

	return out
}

// LiveAccountsCached 只读内存/磁盘快照里的实时账号数据，绝不发网络请求。
//
// embed 轮询（5 秒一次）用它：冷启动无快照时返回空 map 而不是同步拉取，
// 否则一次轮询就可能被官方接口拖住几秒。快照的新鲜度由 LiveAccounts
// 的 SWR 机制负责（主面板打开时触发后台刷新），这里只消费、不触发。
// 磁盘快照也算数据：它是上次成功拉到的那份，空着不显示比显示旧数更差——
// 旧数至少还标着周期文案，空着则用户连"有没有包"都不知道。
func LiveAccountsCached() map[string]*LiveAccount {
	liveCacheInited.Do(func() {
		liveCache.Lock()
		loadLiveCacheDisk()
		liveCache.Unlock()
	})

	liveCache.Lock()
	defer liveCache.Unlock()
	out := map[string]*LiveAccount{}
	for _, id := range []variant.ID{variant.CN, variant.Intl} {
		if acc, ok := liveCache.data[id]; ok && acc != nil {
			out[string(id)] = acc
		}
	}
	return out
}

// StoreLiveAccount 把一份刚拉到的实时账号数据写回内存/磁盘快照。
//
// 给 /api/accounts/quota?refresh=1 用：主面板强制刷新主账号额度后，
// embed 面板轮询的 LiveAccountsCached() 立刻读到同一份数据，两处不再
// 各显示各的旧值（2026-12-31 用户：主面板 3,113.44/3,898、小面板 684/3,798）。
// 只接受成功数据；失败时不要覆盖已有快照。
func StoreLiveAccount(id variant.ID, acc *LiveAccount) {
	if acc == nil || !acc.OK {
		return
	}
	liveCacheInited.Do(func() {
		liveCache.Lock()
		loadLiveCacheDisk()
		liveCache.Unlock()
	})
	cp := *acc
	cp.Stale = false
	liveCache.Lock()
	if liveCache.data == nil {
		liveCache.data = map[variant.ID]*LiveAccount{}
	}
	if liveCache.at == nil {
		liveCache.at = map[variant.ID]time.Time{}
	}
	liveCache.data[id] = &cp
	liveCache.at[id] = time.Now()
	saveLiveCacheDisk()
	liveCache.Unlock()
}

// InvalidateLiveCache 使指定档位的实时账号缓存失效。在导入新凭据后调用。
func InvalidateLiveCache(id variant.ID) {
	liveCache.Lock()
	defer liveCache.Unlock()
	delete(liveCache.data, id)
	delete(liveCache.at, id)
}

// ValidateAndProbeToken 使用真实 UA 与设备指纹向官方 /v3/config 发起一次探测，
// 校验 Token 的合法性，并解析出可用模型与账号信息。
func ValidateAndProbeToken(id variant.ID, token, uid string) (*credential.Credential, error) {
	return validateAndProbeToken(id, token, uid, liveJSON)
}

func validateAndProbeToken(id variant.ID, token, requestedUID string, fetch func(string, string, string, string, string, io.Reader, map[string]string) ([]byte, error)) (*credential.Credential, error) {
	token = strings.TrimSpace(token)
	token = strings.TrimPrefix(token, "Bearer ")
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, fmt.Errorf("Token 不能为空")
	}

	endpoint, ok := liveEndpoint[id]
	if !ok {
		return nil, fmt.Errorf("不支持的后端档位: %s", id)
	}

	// A user-entered UID is only a comparison, never sent as identity evidence.
	data, err := fetch(endpoint, "/v3/config", http.MethodGet, token, "", nil, liveCommonHeaders(id))
	if err != nil {
		return nil, fmt.Errorf("Token 验证失败: %w", err)
	}

	var cfg struct {
		Account struct {
			UID      string `json:"uid"`
			Nickname string `json:"nickname"`
		} `json:"account"`
		User struct {
			UID      string `json:"uid"`
			Nickname string `json:"nickname"`
		} `json:"user"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("官方账号资料无法解析")
	}
	finalUID, userUID := strings.TrimSpace(cfg.Account.UID), strings.TrimSpace(cfg.User.UID)
	if finalUID != "" && userUID != "" && finalUID != userUID {
		return nil, fmt.Errorf("官方账号资料的 UID 不一致")
	}
	if finalUID == "" {
		finalUID = userUID
	}
	if finalUID == "" {
		return nil, fmt.Errorf("官方接口未独立确认该令牌的 UID，未导入；请使用官方登录流程")
	}
	if entered := strings.TrimSpace(requestedUID); entered != "" && entered != finalUID {
		return nil, fmt.Errorf("填写的 UID 与官方账号不一致，未导入")
	}

	nickname := cfg.Account.Nickname
	if nickname == "" {
		nickname = cfg.User.Nickname
	}
	if nickname == "" {
		nickname = "WebUser"
	}

	domain := "www.workbuddy.ai"
	if id == variant.CN {
		domain = "www.codebuddy.cn"
	}

	return &credential.Credential{
		Token:              token,
		UID:                finalUID,
		Nickname:           nickname,
		Domain:             domain,
		ExpiresAtMs:        time.Now().Add(30 * 24 * time.Hour).UnixMilli(),
		RefreshExpiresAtMs: time.Now().Add(60 * 24 * time.Hour).UnixMilli(),
	}, nil
}

// FetchAccountLive 用指定账号凭据拉取实时模型清单与积分包。
// 与 fetchLiveAccount 的区别：不读客户端当前登录态，用于多账号场景下
// 查看"其他账号"各自可用的模型（供勾选注入主账号桌面端）。
func FetchAccountLive(id variant.ID, cred credential.Credential) (*LiveAccount, error) {
	if id != variant.CN && id != variant.Intl {
		return nil, fmt.Errorf("不支持的档位: %s", id)
	}
	if strings.TrimSpace(cred.Token) == "" {
		return nil, fmt.Errorf("账号凭据里没有可用的令牌")
	}
	acc := &LiveAccount{
		UID:             cred.UID,
		Nickname:        cred.Nickname,
		CredKind:        credKindOf(cred),
		UnsealedBy:      cred.UnsealedBy,
		HasRefreshToken: strings.TrimSpace(cred.RefreshToken) != "",
		ExpiresAt:       cred.ExpiresAtMs,
	}
	endpoint := liveEndpoint[id]
	models, promos, err := fetchLiveModels(endpoint, cred, id)
	if err != nil {
		return acc, fmt.Errorf("拉取模型清单失败: %w", err)
	}
	acc.Models = models
	acc.Promos = promos
	acc.ModelCapsVersion = liveModelCapsVersion
	acc.OK = true
	// 积分余量拿不到不致命：模型清单已经拿到。
	if pkgs, err := fetchLivePackages(endpoint, cred); err == nil {
		acc.Packages = pkgs
	}
	return acc, nil
}

// fetchLiveAccount 实际拉取一侧的数据。网络错误一律降级成 Err，
// 不让单侧的失败拖垮整个面板。
func fetchLiveAccount(probe *variant.Probe, id variant.ID) *LiveAccount {
	acc := &LiveAccount{}
	cred, err := readCredential(probe, id)
	acc.UID = cred.UID
	acc.Nickname = cred.Nickname
	acc.CredKind = credKindOf(cred)
	acc.UnsealedBy = cred.UnsealedBy
	acc.HasRefreshToken = strings.TrimSpace(cred.RefreshToken) != ""
	acc.ExpiresAt = cred.ExpiresAtMs
	if err != nil {
		// 这里如实回 credKindOf 的判定：还是信封就是 envelope，
		// 界面据此提示"要装/修客户端"，而不是笼统一句读不到。
		acc.Err = err.Error()
		return acc
	}
	if cred.Token == "" {
		acc.Err = "凭据里没有可用的令牌"
		return acc
	}
	endpoint := liveEndpoint[id]

	models, promos, err := fetchLiveModels(endpoint, cred, id)
	if err != nil {
		acc.Err = "拉模型清单失败：" + err.Error()
		return acc
	}
	acc.Models = models
	acc.Promos = promos
	acc.ModelCapsVersion = liveModelCapsVersion
	acc.OK = true

	// 积分余量拿不到不致命：模型与活动已经足够展示。
	if pkgs, err := fetchLivePackages(endpoint, cred); err == nil {
		acc.Packages = pkgs
	}
	return acc
}

// liveJSONMaxAttempts 是只读 GET 的最大尝试次数。
//
// 官方 /v3/config 对同一令牌的短时间连续/并发请求会偶发 429
// （实测 2026-12-21：429 后隔 250~500ms 再打就 200，没有 Retry-After）。
// 以前一次 429 就判失败，还会被国际侧早已下线的 /v2/enterprises/personal/models
// 回退盖成一句"HTTP 404"，界面上就成了"额度读取失败：拉模型清单失败：HTTP 404"。
const liveJSONMaxAttempts = 3

// liveJSON 发一次官方接口请求（10 秒超时）。只读。
// extra 是额外请求头：/v3/config 必须带 X-Product 与 User-Agent，
// 缺了会被网关 400 拒掉（实测 2026-09-26）。
//
// 只读 GET 遇到 429 / 5xx 或非超时的网络错误会自动重试（最多 3 次，
// 退避 250ms、600ms；有 Retry-After 则按它但最多等 2 秒）。写请求不重试。
func liveJSON(endpoint, path, method, token, uid string, body io.Reader, extra map[string]string) ([]byte, error) {
	attempts := 1
	if method == http.MethodGet {
		attempts = liveJSONMaxAttempts
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		data, wait, retryable, err := liveJSONOnce(endpoint, path, method, token, uid, body, extra)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !retryable || i == attempts-1 {
			break
		}
		if wait <= 0 {
			wait = time.Duration(250+350*i)*time.Millisecond +
				time.Duration(time.Now().UnixNano()%100)*time.Millisecond
		}
		time.Sleep(wait)
	}
	return nil, lastErr
}

// liveJSONOnce 是 liveJSON 的单次尝试；额外回报"是否值得重试"与建议等待时长。
func liveJSONOnce(endpoint, path, method, token, uid string, body io.Reader, extra map[string]string) (data []byte, wait time.Duration, retryable bool, err error) {
	req, err := http.NewRequest(method, endpoint+path, body)
	if err != nil {
		return nil, 0, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-User-Id", uid)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	// 走 netroute：环境变量/系统代理先探活，代理没在跑就直连。
	// 以前这里用 http.Client 的默认 Transport，只认环境变量——
	// 代理端口关着时整个面板的模型清单都拉不到（2026-10-26 实测）。
	resp, err := netrouteClient().Do(req)
	if err != nil {
		// 超时已经等满 10 秒，再重试只会更慢；EOF/连接被断这类瞬时错误可以重试。
		var ne net.Error
		retry := !(errors.As(err, &ne) && ne.Timeout())
		return nil, 0, retry, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, 0, true, err
	}
	if resp.StatusCode != http.StatusOK {
		ra := parseRetryAfter(resp.Header.Get("Retry-After"))
		retry := resp.StatusCode == http.StatusTooManyRequests ||
			(resp.StatusCode >= 500 && resp.StatusCode <= 599)
		if resp.StatusCode == http.StatusTooManyRequests {
			return nil, ra, retry, fmt.Errorf("HTTP 429（请求过于频繁，稍后重试）")
		}
		return nil, ra, retry, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var envelope struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
		Msg  string          `json:"msg"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, 0, false, err
	}
	if envelope.Code != 0 && envelope.Code != 200 {
		return nil, 0, false, fmt.Errorf("code %d: %s", envelope.Code, envelope.Msg)
	}
	return envelope.Data, 0, false, nil
}

// parseRetryAfter 解析 Retry-After 秒数（只认秒数形态），最多等 2 秒。
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	d := time.Duration(n) * time.Second
	if d > 2*time.Second {
		d = 2 * time.Second
	}
	return d
}

// xProductHeader 是产品请求必须带的 X-Product 值（= 各侧 deploymentType，
// 来自两侧 product.json；拦截器对所有产品请求统一注入，/v3/config 缺了不行）。
var xProductHeader = map[variant.ID]string{
	variant.CN:   "workbuddy",
	variant.Intl: "workbuddy-ai",
}

// liveCommonHeaders 各接口通用额外头。采用官方 Electron 桌面端真实 UA、持久化设备指纹与平台头，
// 彻底剥离任何 wbmux 特征，杜绝被服务端作为非官方脚本捕获。
func liveCommonHeaders(id variant.ID) map[string]string {
	return telemetry.CommonHeaders(id, "", "")
}

// fetchLiveModels 拉实时模型清单与活动。
//
// 首选 GET /v3/config——桌面端产品配置用的就是这份（必须配合新版桌面端 UA，
// 否则服务端会下发已废弃的旧模型目录）：模型、中文描述、上下文窗口、限时免费
// 活动与档位信息全在里面，再由 filterSelectableAgentModels 收敛到 cli agent 的
// 模型选择器清单。
//
// 回退路径 /v2/enterprises/personal/models 只在**国内侧**还保留（国际侧实测
// 固定 404 Route Not Found，再试只会把 /v3/config 的真正失败原因盖成 404）。
//
// 同一令牌的并发调用（额度页 + 模型页 + 自动同步 + 主快照）会合并成一次上游
// 请求：/v3/config 对同一令牌的并发请求很容易触发 429。
func fetchLiveModels(endpoint string, cred credential.Credential, id variant.ID) (models []LiveModel, promos []LivePromo, err error) {
	key := endpoint + "|" + cred.Token
	liveModelsInflight.Lock()
	if liveModelsInflight.m == nil {
		liveModelsInflight.m = map[string]*liveModelsCall{}
	}
	if call, ok := liveModelsInflight.m[key]; ok {
		liveModelsInflight.Unlock()
		<-call.done
		return call.models, call.promos, call.err
	}
	call := &liveModelsCall{done: make(chan struct{})}
	liveModelsInflight.m[key] = call
	liveModelsInflight.Unlock()

	defer func() {
		call.models, call.promos, call.err = models, promos, err
		liveModelsInflight.Lock()
		delete(liveModelsInflight.m, key)
		liveModelsInflight.Unlock()
		close(call.done)
	}()
	return fetchLiveModelsUnshared(endpoint, cred, id)
}

type liveModelsCall struct {
	done   chan struct{}
	models []LiveModel
	promos []LivePromo
	err    error
}

var liveModelsInflight struct {
	sync.Mutex
	m map[string]*liveModelsCall
}

func fetchLiveModelsUnshared(endpoint string, cred credential.Credential, id variant.ID) ([]LiveModel, []LivePromo, error) {
	hdr := liveCommonHeaders(id)
	raw, err := liveJSON(endpoint, "/v3/config", "GET", cred.Token, cred.UID, nil, hdr)
	if err != nil {
		if id != variant.CN {
			// 国际侧没有 /v2/enterprises/personal/models 这条回退路由，
			// 直接把 /v3/config 的真实错误（429/网络/…）透出去。
			return nil, nil, err
		}
		raw2, err2 := liveJSON(endpoint, "/v2/enterprises/personal/models", "GET", cred.Token, cred.UID, nil, nil)
		if err2 != nil {
			return nil, nil, fmt.Errorf("%w（回退 /v2/enterprises/personal/models 也失败：%v）", err, err2)
		}
		raw = raw2
	}
	var doc struct {
		Models     []liveModelRaw `json:"models"`
		Promotions []livePromoRaw `json:"modelPromotions"`
		// ModelTiers 是官方的档位分层（目前只有一档 gpt-pro-only）。
		// 不解析它的话，Pro Only 模型会和普通付费模型长得一模一样。
		ModelTiers []liveTierRaw `json:"modelTiers"`
		// Agents 是官方各 agent 可用的模型清单。国内版 /v3/config 的 models
		// 是全量后端模型目录（含补全/提交信息/旧版 agent 的内部模型），
		// 主对话界面模型选择器只看主对话 agent 引用的模型，见 filterPrimaryAgentModels。
		Agents []liveAgentRaw `json:"agents"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	byID := map[string]LiveModel{}
	var order []string
	add := func(m liveModelRaw) {
		if m.ID == "" {
			return
		}
		if _, ok := byID[m.ID]; ok {
			return
		}
		lm := LiveModel{
			ID:                m.ID,
			Name:              m.Name,
			RateRaw:           m.Credits,
			ContextWindow:     m.ContextWindow,
			OnlyReasoning:     m.OnlyReasoning,
			SupportsReasoning: m.SupportsReasoning != nil && *m.SupportsReasoning,
		}
		if len(m.Reasoning) > 0 {
			lm.Reasoning = append(json.RawMessage(nil), m.Reasoning...)
		}
		if mm := creditsRateRe.FindStringSubmatch(m.Credits); mm != nil {
			lm.Rate = parseRateNumber(mm[1])
		}
		byID[m.ID] = lm
		order = append(order, m.ID)
	}
	// 同一模型可能出现在多个配置层，字段补齐规则：
	//   - 文本类（描述）：先到先得，后层只补空
	//   - 数值类（上下文/输出上限）：为 0 才补，避免后层的 0 覆盖真实值
	//   - 能力开关：取或。缺字段被解析成 false，若按"覆盖"处理，
	//     后一层没写这个键就会把前一层给的能力抹掉。这些键只会被
	//     厂商用来授予能力，不会用来显式收回，取或才是安全语义。
	fill := func(m liveModelRaw) {
		if lm, ok := byID[m.ID]; ok {
			if lm.Desc == "" {
				lm.Desc = m.DescriptionZh
				if lm.Desc == "" {
					lm.Desc = m.DescriptionEn
				}
			}
			if lm.Ctx == 0 {
				lm.Ctx = m.MaxInputTokens
			}
			if lm.MaxOutput == 0 {
				lm.MaxOutput = m.MaxOutputTokens
			}
			lm.Tools = lm.Tools || m.SupportsToolCall
			lm.Images = lm.Images || m.SupportsImages
			if m.SupportsReasoning != nil && *m.SupportsReasoning {
				lm.SupportsReasoning = true
			}
			lm.OnlyReasoning = lm.OnlyReasoning || m.OnlyReasoning
			if len(lm.Reasoning) == 0 && len(m.Reasoning) > 0 {
				lm.Reasoning = append(json.RawMessage(nil), m.Reasoning...)
			}
			if lm.ContextWindow == nil && m.ContextWindow != nil {
				lm.ContextWindow = m.ContextWindow
			}
			byID[m.ID] = lm
		}
	}
	for _, m := range doc.Models {
		add(m)
		fill(m)
	}
	out := make([]LiveModel, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	out = filterSelectableAgentModels(out, id, doc.Agents)
	applyFreeNow(out, doc.Promotions)
	applyTiers(out, doc.ModelTiers)
	sortLiveModels(out)
	return out, promosOf(doc.Promotions), nil
}

// liveAgentRaw 是 /v3/config 中 agents[] 的原文结构（只取判定需要的字段）。
type liveAgentRaw struct {
	Name   string   `json:"name"`
	Models []string `json:"models"`
}

// filterSelectableAgentModels 按客户端模型选择器的数据来源收敛模型清单。
//
// 新版 WorkBuddy 配置（配套新版 UA 获取）用 agents 中 name=cli 的模型数组作为
// 模型选择器的可选清单：/v3/config 的 models 仍含 hy4ctrl、hy4dev*、codewise-*
// 等内部/实验模型（实测 62 个），直接展示会把它们混进"账号可选模型"里。
// 旧版配置没有 cli agent，则国内侧退回主对话（craft / ask / plan）引用集合。
// agents 缺失或结构变化时退回不过滤，避免整份清单被清空。
func filterSelectableAgentModels(models []LiveModel, id variant.ID, agents []liveAgentRaw) []LiveModel {
	if len(agents) == 0 {
		return models
	}
	allow := map[string]bool{}
	pick := func(names ...string) {
		for _, ag := range agents {
			name := strings.ToLower(strings.TrimSpace(ag.Name))
			hit := false
			for _, want := range names {
				if name == want {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			for _, mid := range ag.Models {
				if clean := strings.TrimSpace(mid); clean != "" {
					allow[clean] = true
				}
			}
		}
	}
	pick("cli")
	if len(allow) == 0 && id == variant.CN {
		pick("craft", "ask", "plan")
	}
	if len(allow) == 0 {
		return models
	}
	out := make([]LiveModel, 0, len(allow))
	for _, m := range models {
		if allow[m.ID] {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return models
	}
	return out
}

// liveTierRaw 对应 modelTiers 里一档的原文结构。
//
// 实测（2026-10-26，国际侧 /v3/config）：
//
//	{"id":"gpt-pro-only","badge":{"label":"Pro Only"},"enabled":true,
//	 "tier":"standard","requiredUserType":"standard",
//	 "modelIds":[gpt-6-astra, gpt-6.1-sol, gpt-6-sol, ... ]}
//
// 这些模型在 models 数组里的倍率是正常的（x1.33 之类），长得和普通付费
// 模型一样；只有这里标了档位。所以"能不能用"必须查这张表，不能看倍率。
type liveTierRaw struct {
	ID               string `json:"id"`
	Enabled          bool   `json:"enabled"`
	Tier             string `json:"tier"`
	RequiredUserType string `json:"requiredUserType"`
	// AccessMode 是档位的限制方式。实测只有 "paywall"（Pro Only / 仅面向 Pro 用户，
	// 不可调用）是真锁定；国内版"订阅优先"档（accessMode 缺省）只是资源紧张时
	// 订阅会员优先调度，模型仍可正常调用，不能标成 Locked。
	AccessMode string   `json:"accessMode"`
	ModelIDs   []string `json:"modelIds"`
	Badge      struct {
		Label string `json:"label"`
	} `json:"badge"`
	Hover struct {
		TextZh string `json:"textZh"`
		TextEn string `json:"textEn"`
	} `json:"hover"`
}

// applyTiers 给需要更高档位的模型打上 Locked。
//
// 只认 enabled 的档位：官方把活动关掉（enabled=false）就等于放开，
// 这时还拦着会误伤。徽章文字原样带出去，界面照抄，不替官方编理由。
func applyTiers(models []LiveModel, tiers []liveTierRaw) {
	if len(tiers) == 0 {
		return
	}
	locked := map[string]liveTierRaw{}
	for _, t := range tiers {
		if !t.Enabled {
			continue
		}
		// 只有 paywall 档位才真正不可调用；"订阅优先"等提示性档位不算锁定。
		if strings.ToLower(strings.TrimSpace(t.AccessMode)) != "paywall" {
			continue
		}
		for _, id := range t.ModelIDs {
			locked[id] = t
		}
	}
	if len(locked) == 0 {
		return
	}
	for i := range models {
		t, ok := locked[models[i].ID]
		if !ok {
			continue
		}
		models[i].Locked = true
		models[i].TierBadge = t.Badge.Label
		if models[i].TierBadge == "" {
			models[i].TierBadge = "限量档位"
		}
		models[i].TierHint = t.Hover.TextZh
		if models[i].TierHint == "" {
			models[i].TierHint = t.Hover.TextEn
		}
	}
}

// liveModelRaw 是配置里一条模型的原文结构。
//
// 抽成具名类型而不是就地写匿名结构：这份字段表原先在三处各写了一遍
// （v3/config、include 层、补齐逻辑），加字段时漏掉一处就会静默丢数据。
type liveModelRaw struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Credits         string `json:"credits"`
	DescriptionZh   string `json:"descriptionZh"`
	DescriptionEn   string `json:"descriptionEn"`
	MaxInputTokens  int    `json:"maxInputTokens"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
	// 能力开关。官方配置里确实带这两个键（实测 2026-09-27：
	// deepseek-v4.1-flash 与两个限时免费混元模型都是 true），
	// 是"这个后端模型支不支持工具/图片"的权威来源，别靠猜。
	SupportsToolCall bool `json:"supportsToolCall"`
	SupportsImages   bool `json:"supportsImages"`
	// SupportsReasoning 用指针区分"官方没写"与"官方明确写 false"：
	// 配置分层里后层没写这个键不能把前层授予的思考能力抹掉（取或语义）。
	SupportsReasoning *bool              `json:"supportsReasoning"`
	OnlyReasoning     bool               `json:"onlyReasoning"`
	Reasoning         json.RawMessage    `json:"reasoning"`
	ContextWindow     *LiveContextWindow `json:"contextWindow,omitempty"`
}

// livePromoRaw 对应 modelPromotions 的原文结构（只取界面要用的字段）。
type livePromoRaw struct {
	Badge struct {
		Label string `json:"label"`
		Color string `json:"color"`
	} `json:"badge"`
	// Discount 必须是指针：国内新版配置里有一类「只显示标签」的活动
	// （如夜间折扣的白天提示、限时折扣的标签），discount 直接是 null。
	// 若用值类型 + float64，factor 缺省会被解成 0，applyFreeNow 就会把
	// 收费模型误判成免费（glm-5.2 / deepseek-v4.1-flash / deepseek-v4-pro /
	// space-bunny 都中招）。只有 discount 非空且明确写出 factor=0 才算免费。
	Discount *struct {
		Factor *float64 `json:"factor"`
	} `json:"discount"`
	Enabled bool `json:"enabled"`
	Hover   struct {
		TextZh string `json:"textZh"`
	} `json:"hover"`
	ModelIDs []string `json:"modelIds"`
	Priority int      `json:"priority"`
	Schedule struct {
		Timezone   string `json:"timezone"`
		ValidFrom  string `json:"validFrom"`
		ValidUntil string `json:"validUntil"`
	} `json:"schedule"`
}

// promosOf 从原文活动列表里挑出界面要展示的：enabled 且带 badge 的。
// 时间字段原样透传，不解析——界面显示"至 2026-09-30"足够，
// 解析错了反而误导（与限流重置时间同一原则）。
func promosOf(raw []livePromoRaw) []LivePromo {
	var out []LivePromo
	for _, p := range raw {
		if !p.Enabled {
			continue
		}
		lp := LivePromo{
			Label:      p.Badge.Label,
			Color:      p.Badge.Color,
			ModelIDs:   p.ModelIDs,
			ValidFrom:  p.Schedule.ValidFrom,
			ValidUntil: p.Schedule.ValidUntil,
			TextZh:     p.Hover.TextZh,
		}
		out = append(out, lp)
	}
	return out
}

// isFreeNow 判定活动是否是真正的限时免费：enabled、discount 非空且
// 明确给出 factor=0。discount 为 null（纯标签活动）或没写 factor 都不算。
func (p livePromoRaw) isFreeNow() bool {
	return p.Enabled && p.Discount != nil && p.Discount.Factor != nil && *p.Discount.Factor == 0
}

// applyFreeNow 给被"折扣因子为 0 且已启用"的活动覆盖的模型打上 FreeNow。
//
// 只认 enabled 与 factor==0——**不看 validFrom / validUntil**。
//
// 2026-12-15 的教训：活动里写着 validUntil "2026-12-15T00:00:00+08:00"，
// 代码按「零点一到就到期」把它判失效，于是当天把 deepseek-v4.1-flash 从
// 「国际免费」里摘掉了；可官方自己在 15 日白天仍显示 Free now、模型倍率
// 也还是 x0.00。更深一层的教训是**活动时间只是官方给的提醒/展示文案**：
// 官方随时可能续期、提前下线、或活动配置晚于时间下发，拿本地时钟去决定
// 模型能不能用，就是在替官方做它没做的决定——用户以为模型丢了，只剩
// 付费的 0.11x 条目。所以这里不再用时间做判据：只要活动还是 enabled、
// 折扣因子还是 0，就标 FreeNow；活动真下线了，官方会 disabled/改 factor，
// 那一刻自然失效。
//
// 时间字段仍原样留在 Promos 里给界面展示「至 X 日」，但那只是提醒。
func applyFreeNow(models []LiveModel, promos []livePromoRaw) {
	for _, p := range promos {
		if !p.isFreeNow() {
			continue
		}
		for i := range models {
			for _, id := range p.ModelIDs {
				if models[i].ID == id {
					models[i].FreeNow = true
					models[i].FreeLabel = p.Badge.Label
				}
			}
		}
	}
}

func sortLiveModels(models []LiveModel) {
	sort.SliceStable(models, func(i, j int) bool { return models[i].Rate > models[j].Rate })
}

type packageDetailMeta struct {
	Name           string
	CycleStartTime string
	CycleEndTime   string
	ExpireMs       int64
}

func fetchPackageDetailsMap(endpoint string, cred credential.Credential, codes []string) map[string]packageDetailMeta {
	if len(codes) == 0 {
		return nil
	}
	payload, _ := json.Marshal(map[string]any{
		"PageNumber":         1,
		"PageSize":           50,
		"Status":             []int{0, 3},
		"PackageCodes":       codes,
		"IsDisplayTotalInfo": true,
	})

	resMap := make(map[string]packageDetailMeta)
	var mu sync.Mutex
	parseResp := func(raw []byte) {
		var doc struct {
			Accounts []struct {
				PackageCode      string `json:"PackageCode"`
				PackageName      string `json:"PackageName"`
				CycleStartTime   string `json:"CycleStartTime"`
				CycleEndTime     string `json:"CycleEndTime"`
				DeductionEndTime int64  `json:"DeductionEndTime"`
			} `json:"Accounts"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, acc := range doc.Accounts {
			if acc.PackageCode == "" {
				continue
			}
			meta := packageDetailMeta{
				Name:           acc.PackageName,
				CycleStartTime: acc.CycleStartTime,
				CycleEndTime:   acc.CycleEndTime,
			}
			if acc.CycleEndTime != "" {
				if t, err := time.Parse("2006-01-02 15:04:05", acc.CycleEndTime); err == nil {
					meta.ExpireMs = t.UnixMilli()
				}
			}
			if meta.ExpireMs == 0 && acc.DeductionEndTime > 0 {
				meta.ExpireMs = acc.DeductionEndTime
			}
			resMap[acc.PackageCode] = meta
		}
	}

	// 免费/权益/赠送包 与 付费包 并行查询，减少往返握手耗时
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if rawFree, err := liveJSON(endpoint, "/billing/meter/get-user-resource-free-packages", "POST", cred.Token, cred.UID, bytes.NewReader(payload), nil); err == nil {
			parseResp(rawFree)
		}
	}()
	go func() {
		defer wg.Done()
		if rawPaid, err := liveJSON(endpoint, "/billing/meter/get-user-resource-paid-packages", "POST", cred.Token, cred.UID, bytes.NewReader(payload), nil); err == nil {
			parseResp(rawPaid)
		}
	}()
	wg.Wait()

	return resMap
}

// fetchLivePackages 拉积分包余量（轻量首屏快速接口，不发额外深层明细查询）。
func fetchLivePackages(endpoint string, cred credential.Credential) ([]LivePackage, error) {
	raw, err := liveJSON(endpoint, "/billing/meter/get-user-resource-summary", "POST", cred.Token, cred.UID, strings.NewReader("{}"), nil)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Packages []struct {
			PackageCode  string      `json:"PackageCode"`
			Total        json.Number `json:"CycleTotalCapacity"`
			Remain       json.Number `json:"CycleRemainCapacity"`
			Used         json.Number `json:"CycleUsedCapacity"`
			CapacityUnit string      `json:"CapacityUnit"`
		} `json:"Packages"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var out []LivePackage
	for _, p := range doc.Packages {
		lc := LivePackage{Code: p.PackageCode, Unit: p.CapacityUnit}
		lc.Total, _ = p.Total.Float64()
		lc.Remain, _ = p.Remain.Float64()
		lc.Used, _ = p.Used.Float64()
		out = append(out, lc)
	}

	return EnhancePackagesWithMeta(out), nil
}

// parseRateNumber 从 "2.00" 这类片段解析倍数；解析不了返回 0。
func parseRateNumber(s string) float64 {
	var f float64
	_, _ = fmt.Sscanf(s, "%g", &f)
	return f
}

// FreeCard 是一张免费/奖励积分卡的明细。
//
// 汇总接口（get-user-resource-summary）只按 PackageCode 聚合，81 张卡会被
// 合成一行；要拿到"哪张卡哪天到期"必须调 get-user-resource-free-packages，
// 按 code 展开后逐张返回。实测一次 77KB，所以只在需要明细时调。
type FreeCard struct {
	Code     string  `json:"code"`
	Total    float64 `json:"total"`
	Remain   float64 `json:"remain"`
	Used     float64 `json:"used"`
	CycleEnd string  `json:"cycleEnd,omitempty"` // 官方到期时刻原文；官方没给时为解析出的本地时间
	EndMs    int64   `json:"endMs,omitempty"`    // 解析出的到期毫秒时间戳；解析失败为 0
	Reason   string  `json:"reason,omitempty"`   // 发放来源（如"Buddy 加油站签到"）
}

// freeCardRaw 是 get-user-resource-free-packages 返回的单张卡。
//
// expiry 字段照官方/社区实测取舍：先看 CycleEndTime；一次性/活动包另给
// DeductionEndTime（毫秒；缺失回落 ExpiredTime），两者取更早的那个——官方
// 扣费和详情页都按这个到期时刻展示（参考 cc-switch / workbuddy2api-panel）。
type freeCardRaw struct {
	ResourceID          string      `json:"ResourceId"`
	PackageCode         string      `json:"PackageCode"`
	CycleCapacitySize   json.Number `json:"CycleCapacitySize"`
	CycleCapacityRemain json.Number `json:"CycleCapacityRemain"`
	CycleCapacityUsed   json.Number `json:"CycleCapacityUsed"`
	CycleEndTime        string      `json:"CycleEndTime"`
	ExpiredTime         string      `json:"ExpiredTime"`
	DeductionEndTime    json.Number `json:"DeductionEndTime"`
	AccountAttributes   []struct {
		Key   string `json:"Key"`
		Value string `json:"Value"`
	} `json:"AccountAttributes"`
}

// parseBillingTime 解析官方不带时区的本地时间串。
func parseBillingTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// freeCardExpiry 选出这张卡真正清零的时刻，返回展示原文与毫秒时间戳。
//
// 优先级与参考实现一致：CycleEndTime 与 DeductionEndTime（缺失回落
// ExpiredTime）里更早的那个；两个都没有就不给时间，绝不编。
func freeCardExpiry(a freeCardRaw) (raw string, endMs int64) {
	cycleAt, cycleOK := parseBillingTime(a.CycleEndTime)
	var resAt time.Time
	var resRaw string
	resOK := false
	if n, err := a.DeductionEndTime.Float64(); err == nil && n > 0 {
		resAt = time.UnixMilli(int64(n))
		resRaw = resAt.Local().Format("2006-01-02 15:04:05")
		resOK = true
	} else if t, ok := parseBillingTime(a.ExpiredTime); ok {
		resAt = t
		resRaw = strings.TrimSpace(a.ExpiredTime)
		resOK = true
	}
	switch {
	case cycleOK && resOK:
		if resAt.Before(cycleAt) {
			return resRaw, resAt.UnixMilli()
		}
		// 同一时刻优先保留官方 CycleEndTime 原文。
		return strings.TrimSpace(a.CycleEndTime), cycleAt.UnixMilli()
	case cycleOK:
		return strings.TrimSpace(a.CycleEndTime), cycleAt.UnixMilli()
	case resOK:
		return resRaw, resAt.UnixMilli()
	default:
		return strings.TrimSpace(a.CycleEndTime), 0
	}
}

// FetchFreeCards 按 PackageCode 拉逐张卡明细（自动翻页，最多 10 页）。
//
// codes 来自资源汇总接口的 Packages[].PackageCode。返回的卡已按到期时间
// 升序（最先清零的在前），方便面板直接展示。
func FetchFreeCards(endpoint string, cred credential.Credential, codes []string) ([]FreeCard, error) {
	if len(codes) == 0 {
		return nil, nil
	}
	const pageSize = 200
	const maxPages = 10

	var raws []freeCardRaw
	for page := 1; page <= maxPages; page++ {
		reqBody, err := json.Marshal(map[string]any{
			"PackageCodes": codes,
			"PageNumber":   page,
			"PageSize":     pageSize,
		})
		if err != nil {
			return nil, err
		}
		raw, err := liveJSON(endpoint, "/billing/meter/get-user-resource-free-packages", "POST", cred.Token, cred.UID, bytes.NewReader(reqBody), nil)
		if err != nil {
			return nil, err
		}
		// liveJSON 已经把外层 envelope 的 data 解出来了，这里直接对上 Accounts，
		// 不能再套一层 Data（2026-11-20 踩过：多套一层就永远解析出 0 张卡）。
		var doc struct {
			Accounts []freeCardRaw `json:"Accounts"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		raws = append(raws, doc.Accounts...)
		if len(doc.Accounts) < pageSize {
			break
		}
	}

	out := make([]FreeCard, 0, len(raws))
	seenResource := map[string]bool{}
	for _, a := range raws {
		if a.ResourceID != "" {
			if seenResource[a.ResourceID] {
				continue
			}
			seenResource[a.ResourceID] = true
		}
		c := FreeCard{Code: a.PackageCode}
		c.Total, _ = a.CycleCapacitySize.Float64()
		c.Remain, _ = a.CycleCapacityRemain.Float64()
		c.Used, _ = a.CycleCapacityUsed.Float64()
		if c.Total <= 0 {
			continue
		}
		c.CycleEnd, c.EndMs = freeCardExpiry(a)
		for _, kv := range a.AccountAttributes {
			if kv.Key == "grantReason" && kv.Value != "" {
				c.Reason = kv.Value
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EndMs == 0 || out[j].EndMs == 0 {
			return out[i].Total > out[j].Total
		}
		if out[i].EndMs != out[j].EndMs {
			return out[i].EndMs < out[j].EndMs
		}
		return out[i].Code < out[j].Code
	})
	return out, nil
}

// FreeCardsFor 拉某一侧免费/奖励积分卡的逐张明细（读凭证 + 取 codes 都在内部）。
//
// codes 从已有的账号快照里来，避免为拿 code 再调一次汇总接口。
func FreeCardsFor(probe *variant.Probe, id variant.ID, codes []string) ([]FreeCard, error) {
	cred, err := readCredential(probe, id)
	if err != nil {
		return nil, err
	}
	return FetchFreeCards(liveEndpoint[id], cred, codes)
}

// FreeCardsForAccount 用账号池里某个账号自己的凭据拉逐张赠送卡明细。
//
// 与 FreeCardsFor（只读当前主账号凭据）分开：多账号额度页要给每个账号
// 拉各自真实的赠送包到期时间。
func FreeCardsForAccount(id variant.ID, acc credential.Account, codes []string) ([]FreeCard, error) {
	endpoint, ok := liveEndpoint[id]
	if !ok {
		return nil, fmt.Errorf("不支持的档位: %s", id)
	}
	return FetchFreeCards(endpoint, credential.CredentialOfAccount(acc), codes)
}
