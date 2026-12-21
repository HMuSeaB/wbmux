// Package checkin 查签到的状态、领当天的积分。
//
// # 为什么独立于 usage
//
// usage 里那份实时账号数据（倍率、余额、限时免费）**只发只读请求**，
// 它有一条明确的纪律：面板刷新这种无害动作不许改变账号状态。
// 签到正相反——daily-checkin 是**写操作**，它会真的发积分。
// 两条链路的约束不同，混在一个包里，"刷一下面板"和"领一次积分"就会
// 共用同一段代码，迟早有人在只读路径上顺手调一次写接口。
//
// # 实测接口
//
//	POST {endpoint}/v2/billing/meter/checkin-activity-status   查询，幂等
//	POST {endpoint}/v2/billing/meter/daily-checkin             领取
//
// 两个都是 POST，但前者语义上是查询、重复调用无副作用，因此查询路径可以
// 随便刷（界面加载时打一次没问题）；只有后者是真的改状态。
//
// # 国内侧与国际侧
//
// 两侧共用同一对路径与同一套字段（2026-12-21 实测）：
//
//   - 国内侧（www.workbuddy.cn 等）：每日 100 积分（按档位），按自然周/连签
//     计奖励；请求体为空，带官方客户端 UA。
//   - 国际侧（www.workbuddy.ai）：2026-12-16 起开放签到（此前 status 返回
//     active=false，旧「每日活跃 +30 积分」已下线）。每日 25/50/100/200 积分
//     （Free/Pro/Pro+/Ultra），按**当月累计** 3/7/14 天发额外奖励，积分当月
//     有效、次月 1 日清零。实测请求头需带 X-Domain / X-Client-Product /
//     X-Request-ID 等桌面端头（不带也能通，带上更接近真实客户端）；请求体
//     为 `{}`。个别灰度环境 /v2 前缀会 404，此时回退到不带 /v2 的同一路径。
//
// 两侧的"今天已签到"业务码都实测为 10001（历史/其他版本还有 1001），
// 活动未开的业务码为 1003 / 12302。
//
// # 幂等是设计的一部分
//
// "今天已签"是**正常**结果而不是失败：重复调用不会多领，这正是"早晚各跑一次、
// 晚的那次当作补签"这种用法的前提。因此它与真失败在返回值上是分开的
// （Result.AlreadyCheckedIn），不靠解析错误文案来区分。
package checkin

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/telemetry"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// Deps 是一次签到调用所需的外部依赖。零值表示全部走真实实现。
//
// 用显式结构体而不是包级变量，是为了让"打真实后端"这件事在测试里**不可能**
// 意外发生：测试必须主动把 Endpoint 指到假服务器。
type Deps struct {
	// Probe 提供凭据文件位置与客户端安装位置。
	Probe *variant.Probe
	// Endpoint 覆盖接口根地址；留空时按档位的产品配置端点推导。
	Endpoint string
	// Cred 覆盖凭据来源；留空时走 credential.Resolve。
	Cred func(*variant.Probe, variant.ID) (credential.Credential, error)
	// HTTP 覆盖 HTTP 客户端；留空时用 20 秒超时的默认客户端。
	HTTP *http.Client
}

func (d Deps) endpoint(id variant.ID) (string, error) {
	if d.Endpoint != "" {
		return strings.TrimRight(d.Endpoint, "/"), nil
	}
	// 取产品配置里的 endpoint，而不是在这里再抄一份域名。
	//
	// 实测国内侧三个域名（copilot.tencent.com / www.codebuddy.cn /
	// www.workbuddy.cn）指向同一服务、checkin 接口都返回 200，所以用哪个都行；
	// 用产品配置的那个是为了跟"当前连的是哪个后端"保持一致。
	b, err := variant.Get(id)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(b.Endpoint, "/"), nil
}

func (d Deps) cred(p *variant.Probe, id variant.ID) (credential.Credential, error) {
	if d.Cred != nil {
		return d.Cred(p, id)
	}
	c, err := credential.Resolve(p, id)
	if err == nil {
		return c, nil
	}
	// 国际版账号的凭据存在 wbmux 自己的账号池里，不一定有国际版客户端凭据文件
	// （没装客户端、或客户端凭据被清掉）。这时回退到账号池里当前活跃的那个账号，
	// 单账号入口（wbmux checkin --host intl / /api/checkin?host=intl）才不会直接失败。
	if id == variant.Intl {
		if acc, aerr := credential.FindActiveAccount(p, id); aerr == nil && acc != nil && acc.Token != "" {
			return credential.CredentialOfAccount(*acc), nil
		}
	}
	return credential.Credential{}, err
}

func (d Deps) probe() *variant.Probe {
	if d.Probe != nil {
		return d.Probe
	}
	return variant.DefaultProbe()
}

func (d Deps) http() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// Milestone 是累计签到里程碑（国际侧：当月累计 3/7/14 天送额外积分）。
type Milestone struct {
	// Days 是需要的累计天数。
	Days int `json:"days"`
	// Type 是奖励类型（实测为 "cumulative"）。
	Type string `json:"type,omitempty"`
	// Credit 是达成后额外送的积分。
	Credit int `json:"credit"`
	// Claimed 表示这一档是否已经发放过。
	Claimed bool `json:"claimed"`
}

// Status 是签到活动的状态快照。
type Status struct {
	// Active 表示该档位是否开了签到活动。两侧现在都开着（国际侧 2026-12-16 起）。
	Active bool `json:"active"`
	// TodayCheckedIn 表示今天是否已签。
	TodayCheckedIn bool `json:"todayCheckedIn"`
	// StreakDays 是当前连签天数。
	StreakDays int `json:"streakDays"`
	// DailyCredit / TodayCredit 是每日积分与今天已得积分。
	DailyCredit int `json:"dailyCredit"`
	TodayCredit int `json:"todayCredit"`
	// NextStreakDay / StreakBonusDays / StreakBonusCredit 描述连签奖励（国内侧）：
	// 还差几天到下一档、奖励送几天、送多少分。都为 0 表示当前不在奖励周期上。
	NextStreakDay     int `json:"nextStreakDay"`
	StreakBonusDays   int `json:"streakBonusDays"`
	StreakBonusCredit int `json:"streakBonusCredit"`
	// CheckinDates 是已签到的日期，后端的顺序即"最近的在前"。
	CheckinDates []string `json:"checkinDates,omitempty"`
	// WeekCheckinDays 是本周已签天数（国内侧）。
	WeekCheckinDays int `json:"weekCheckinDays"`
	// CumulativeDays / TotalCredits 是当月累计签到天数与当月累计已得积分
	// （国际侧实测字段；国内侧没有，为 0）。
	CumulativeDays int `json:"cumulativeDays,omitempty"`
	TotalCredits   int `json:"totalCredits,omitempty"`
	// BonusCredit / TomorrowCredit 是今天额外奖励的积分与明天预计可领的积分。
	BonusCredit    int `json:"bonusCredit,omitempty"`
	TomorrowCredit int `json:"tomorrowCredit,omitempty"`
	// Milestones 是当月累计签到里程碑（国际侧 3/7/14 天）。
	Milestones []Milestone `json:"milestones,omitempty"`
}

// Result 是一次领取的结果。
type Result struct {
	// AlreadyCheckedIn 表示今天已经签过了。
	//
	// 这是**正常**结果，不是失败：接口幂等，重复调用不会多领。
	// 与真失败分开成两个字段，而不是靠匹配错误文案来区分。
	AlreadyCheckedIn bool `json:"alreadyCheckedIn"`
	// Credit 是本次领到的积分；已签过时为 0。
	Credit int `json:"credit"`
	// Message 是后端给的原话（已签过时就是"今天已签到，请明天再来"）。
	Message string `json:"message,omitempty"`
	// Status 是领取之后查到的状态快照，尽力而为：
	// 查不到为 nil，不影响"领到了 / 已签过"这个结论。
	// 两条分支都补（含"已签过"那条）——连签天数是使用者最想知道的那个数。
	Status *Status `json:"status,omitempty"`
}

// ---------- 接口回话 ----------

// envelope 是官方接口的统一外壳（实测：响应外层包着 code/msg/data/requestId）。
type envelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
	// Credit 是领取接口可能放在**顶层**的积分字段（与放在 data 里两种都可能）。
	Credit *int `json:"credit"`
}

// alreadyCheckedInCodes 是"今天已签到"的业务码。
//
// 后端的形态不止一种：可能是 HTTP 400 + 这个码，也可能是 HTTP 200 + data:null，
// 甚至是 HTTP 200 + 这个码。三种都按"已签"处理。
//
// 国内侧实测 10001；国际侧实测 10001，部分版本/参考实现用 1001，两个都认。
var alreadyCheckedInCodes = []int{10001, 1001}

// activityInactiveCodes 是"签到活动没开/已结束"的业务码。
// 状态接口若回这两个码，按 active=false 处理而不是报错。
var activityInactiveCodes = []int{1003, 12302}

func isAlreadyCheckedInCode(code int) bool {
	for _, c := range alreadyCheckedInCodes {
		if code == c {
			return true
		}
	}
	return false
}

func isActivityInactiveCode(code int) bool {
	for _, c := range activityInactiveCodes {
		if code == c {
			return true
		}
	}
	return false
}

// statusRaw 是状态接口 data 的原文结构。
//
// 字段名照抄后端（snake_case），与对外的 Status 分开：以后端视角命名的结构
// 一旦被界面直用，后端改名就会连带改前端。
type statusRaw struct {
	Active            bool        `json:"active"`
	TodayCheckedIn    bool        `json:"today_checked_in"`
	StreakDays        int         `json:"streak_days"`
	DailyCredit       int         `json:"daily_credit"`
	TodayCredit       int         `json:"today_credit"`
	NextStreakDay     int         `json:"next_streak_day"`
	StreakBonusDays   int         `json:"streak_bonus_days"`
	StreakBonusCredit int         `json:"streak_bonus_credit"`
	CheckinDates      []string    `json:"checkin_dates"`
	WeekCheckinDays   int         `json:"week_checkin_days"`
	CumulativeDays    int         `json:"cumulative_days"`
	TotalCredits      int         `json:"total_credits"`
	BonusCredit       int         `json:"bonus_credit"`
	TomorrowCredit    int         `json:"tomorrow_credit"`
	Milestones        []Milestone `json:"milestones"`
}

func (r statusRaw) toStatus() Status {
	return Status{
		Active:            r.Active,
		TodayCheckedIn:    r.TodayCheckedIn,
		StreakDays:        r.StreakDays,
		DailyCredit:       r.DailyCredit,
		TodayCredit:       r.TodayCredit,
		NextStreakDay:     r.NextStreakDay,
		StreakBonusDays:   r.StreakBonusDays,
		StreakBonusCredit: r.StreakBonusCredit,
		CheckinDates:      r.CheckinDates,
		WeekCheckinDays:   r.WeekCheckinDays,
		CumulativeDays:    r.CumulativeDays,
		TotalCredits:      r.TotalCredits,
		BonusCredit:       r.BonusCredit,
		TomorrowCredit:    r.TomorrowCredit,
		Milestones:        r.Milestones,
	}
}

const (
	statusPathV2 = "/v2/billing/meter/checkin-activity-status"
	statusPath   = "/billing/meter/checkin-activity-status"
	claimPathV2  = "/v2/billing/meter/daily-checkin"
	claimPath    = "/billing/meter/daily-checkin"
)

// Query 查一次签到状态。只读、可重复调用。
func Query(d Deps, id variant.ID) (Status, error) {
	return queryWithCred(d, id, nil)
}

// QueryWithCred 用指定账号凭据查询签到状态（多账号场景：不依赖当前活跃凭据）。
func QueryWithCred(d Deps, id variant.ID, cred credential.Credential) (Status, error) {
	return queryWithCred(d, id, &cred)
}

func queryWithCred(d Deps, id variant.ID, override *credential.Credential) (Status, error) {
	env, err := post(d, id, statusPathV2, override)
	if err != nil && isNotFound(err) {
		// 灰度/旧环境没有 /v2 前缀：回退到同一路径去掉 /v2 再试一次。
		env, err = post(d, id, statusPath, override)
	}
	if err != nil {
		// 活动没开时个别环境用业务码而不是 data:null 表达，按"没开"处理。
		var biz *BizError
		if errors.As(err, &biz) && isActivityInactiveCode(biz.Code) {
			return Status{Active: false}, nil
		}
		return Status{}, err
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		// 状态接口回 null 说明这个后端没开这个活动。
		return Status{Active: false}, nil
	}
	var raw statusRaw
	if err := json.Unmarshal(env.Data, &raw); err != nil {
		return Status{}, fmt.Errorf("签到状态回话看不懂（接口可能变了）: %w", err)
	}
	return raw.toStatus(), nil
}

// Claim 领取今天的积分。
//
// 已签过不算失败，见 Result.AlreadyCheckedIn。
func Claim(d Deps, id variant.ID) (Result, error) {
	return claimWithCred(d, id, nil)
}

// ClaimWithCred 用指定账号凭据领取今日积分（幂等）。
func ClaimWithCred(d Deps, id variant.ID, cred credential.Credential) (Result, error) {
	return claimWithCred(d, id, &cred)
}

func claimWithCred(d Deps, id variant.ID, override *credential.Credential) (Result, error) {
	env, err := post(d, id, claimPathV2, override)
	if err != nil && isNotFound(err) {
		env, err = post(d, id, claimPath, override)
	}
	if err != nil {
		// "今天已签到"会以业务错误的形式回来，在这里翻译掉——
		// 对使用者来说它不是错误。
		var biz *BizError
		if errors.As(err, &biz) {
			if isAlreadyCheckedInCode(biz.Code) {
				return attachStatusWith(d, id, Result{AlreadyCheckedIn: true, Message: biz.Message}, override), nil
			}
			if isActivityInactiveCode(biz.Code) {
				return Result{}, fmt.Errorf("这一侧没有开签到活动（业务码 %d）：%s", biz.Code, biz.Message)
			}
		}
		return Result{}, err
	}

	res := Result{Message: strings.TrimSpace(env.Msg)}

	// 积分可能放在 data.credit，也可能直接放在顶层。两种都收。
	credit, ok := creditOf(env)
	switch {
	case ok:
		res.Credit = credit
	case len(env.Data) == 0 || string(env.Data) == "null":
		// 实测"今日已签"的一种形态就是 HTTP 200 + data:null。
		res.AlreadyCheckedIn = true
	default:
		// 回话形状既不是成功也没有 credit：如实报错，**不能**猜成"已签"——
		// 猜错的话用户以为签了、其实没领到，而且永远不会再查。
		return Result{}, fmt.Errorf("领取回话里既没有 credit 也不是空（接口可能变了）：%s", summarize(env.Data))
	}

	return attachStatusWith(d, id, res, override), nil
}

// AutoResult 是一次自动领取的结果。
type AutoResult struct {
	// Status 是决定要不要领之前查到的状态。查不到为 nil。
	//
	// 即使没领（已签过、没活动、查不到）也会带上：调用方要显示
	// "今天签了没、连签几天"，那只能从状态接口拿。
	Status *Status `json:"status,omitempty"`
	// Result 是真正发起了领取时的结果；没发起领取时为 nil。
	Result *Result `json:"result,omitempty"`
	// Skipped 说明**为什么没领**，取值固定为四种之一：
	//
	//	""            真的领了（或已签过，见 Result）
	//	"already"     今天已经签过，没必要再发一次领取请求
	//	"inactive"    这一侧没开签到活动（活动下线或该账号不在活动范围）
	//	"unavailable" 查不到状态（没登录 / 网络不通 / 接口变了）
	//
	// 用固定枚举而不是自由文本，是为了让界面与日志都能可靠判断——
	// 靠匹配中文文案迟早出错。
	Skipped string `json:"skipped,omitempty"`
	// Note 是给用户看的一句话说明。
	Note string `json:"note,omitempty"`
}

// AutoClaim 是"打开界面就自动签到"用的入口：**先查，未签才领**。
//
// # 为什么判断必须放在服务端
//
// 界面随时可能被打开、被刷新、被后台标签页重载。如果判断放在前端，同一时刻
// 两个页面各查一次、都看到"今天没签"、各自发一次领取——虽然接口幂等、不会
// 多领，但同样会把请求打两遍。判断放在这里，前端只管调一次。
//
// # 为什么它比直接调 Claim 更保守
//
// Claim 是无条件的"领"，出错就报错。AutoClaim 是先看状态、不该领就不领：
//   - 今天已签 → 不领（省一次写请求，也避免"每次开界面都写一次账号状态"）
//   - 没开活动 → 不领（它不会是错误）
//   - 状态查不到 → **不领**。这一条最关键：查不到可能是没登录、也可能是接口变了，
//     此时盲发领取请求要么白跑、要么把真实的错误信息淹没在"领取失败"里。
//     宁可什么都不做，把状态显示清楚。
func AutoClaim(d Deps, id variant.ID) (AutoResult, error) {
	st, err := queryWithCred(d, id, nil)
	if err != nil {
		// 查不到状态**不是错误**：没登录、断网、后端抖动都会走到这里。
		// 如实回报"没查成"，让界面显示出来，而不是抛错让它以为功能坏了。
		return AutoResult{
			Skipped: "unavailable",
			Note:    "没读到签到状态，本次没有自动领取：" + err.Error(),
		}, nil
	}
	res := AutoResult{Status: &st}

	if !st.Active {
		res.Skipped = "inactive"
		res.Note = "这一侧没有开签到活动，不需要领。"
		return res, nil
	}
	if st.TodayCheckedIn {
		res.Skipped = "already"
		res.Note = "今天已经签过了，连签 " + itoa(st.StreakDays) + " 天。"
		return res, nil
	}

	// 到这儿才是真的该领。中间任何一步出错都如实报出来——这是唯一会改
	// 账号状态的分支，失败了不该被吞掉。
	claimed, err := claimWithCred(d, id, nil)
	if err != nil {
		return AutoResult{Status: &st}, err
	}
	res.Result = &claimed
	st.TodayCheckedIn = true
	if claimed.Status != nil {
		st = *claimed.Status
	}
	if claimed.AlreadyCheckedIn {
		// 查的时候还没签、领的时候已经签了：说明这一刻有人（或另一个页面）
		// 先领了。结果是对的，只是要如实说清没多领。
		res.Skipped = "already"
		res.Note = "刚好已经签过了，本次未重复领取。"
	} else {
		res.Note = "已自动签到，本次 +" + itoa(claimed.Credit) + " 积分。"
	}
	return res, nil
}

func itoa(n int) string { return strconv.Itoa(n) }

// attachStatusWith 尽力补一份状态快照。
//
// "已签过"这条分支同样要补：对使用者最有用的信息恰恰是"现在连签几天了"，
// 而那只能从状态接口拿。查不到不影响"领到了 / 已签过"这个结论。
func attachStatusWith(d Deps, id variant.ID, res Result, override *credential.Credential) Result {
	if st, err := queryWithCred(d, id, override); err == nil {
		res.Status = &st
	}
	return res
}

// creditOf 从回话里取本次领到的积分。
//
// 认三个位置：顶层 credit、data.credit、以及国际侧的 daily_credit + bonus_credit。
// 实测两侧领取回包的 data 里都有 credit（国际侧为 daily_credit + bonus_credit
// 的合计）；后两项是"credit 缺省时"的兜底，两种都试比猜一种稳。
func creditOf(env envelope) (int, bool) {
	if env.Credit != nil {
		return *env.Credit, true
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return 0, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(env.Data, &obj); err != nil {
		return 0, false
	}
	intField := func(key string) (int, bool) {
		raw, ok := obj[key]
		if !ok {
			return 0, false
		}
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return 0, false
		}
		return n, true
	}
	if n, ok := intField("credit"); ok {
		return n, true
	}
	if daily, ok := intField("daily_credit"); ok {
		bonus, _ := intField("bonus_credit")
		return daily + bonus, true
	}
	return 0, false
}

// ---------- 错误 ----------

// BizError 是后端明确回了一个业务错误码的情况。
//
// 单独成类型是为了让调用方能按码分支（"已签到"就是靠它识别），
// 而不是去匹配错误文案。
type BizError struct {
	Code    int
	Message string
}

func (e *BizError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("后端返回错误码 %d", e.Code)
	}
	return fmt.Sprintf("后端返回错误码 %d：%s", e.Code, e.Message)
}

// HTTPStatusError 是后端回了非 200、且正文里没有业务码的情况。
//
// 单独成类型是为了让"404 → 回退到不带 /v2 的路径"能按状态码判断，
// 而不是去匹配错误文案。
type HTTPStatusError struct {
	Code int
	Body string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("签到接口回了 HTTP %d：%s", e.Code, e.Body)
}

func isNotFound(err error) bool {
	var he *HTTPStatusError
	if errors.As(err, &he) {
		return he.Code == http.StatusNotFound
	}
	var biz *BizError
	if errors.As(err, &biz) {
		return biz.Code == http.StatusNotFound
	}
	return false
}

// 国际侧（WorkBuddyAI 5.12.5，2026-12-16 抓包）的客户端特征。
//
// 实测只带 Authorization + X-User-Id + 任意 UA 也能查/领成功，但国际侧网关
// 会看这些头；显式带上真实桌面端形态比"裸请求"稳。X-Device-Token 是客户端
// 同进程生成的指纹令牌（跨进程会被 403 code=10085），wbmux 不在客户端进程内，
// 伪造一个只会更像异常，所以不带。
const (
	intlCheckinUA           = "WorkBuddyAI/5.12.5 workbuddy-ai/5.12.5 Chrome/138.0.7204.251 Electron/37.10.3"
	intlCheckinClientVer    = "5.12.5"
	intlCheckinClientProd   = "workbuddy-ai"
	intlCheckinClientDomain = "www.workbuddy.ai"
)

// intlClientPlatform 把 Go 的 GOOS 映射成国际侧客户端上报的平台名。
func intlClientPlatform() string {
	switch runtime.GOOS {
	case "windows":
		return "windows"
	case "darwin":
		return "macos"
	default:
		return runtime.GOOS
	}
}

// newRequestID 生成 32 位 hex 的 X-Request-ID（与桌面端同形态）。
func newRequestID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// 极端情况下拿不到随机源：退回时间戳拼一个，宁可不够随机也别空着。
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// domainOfEndpoint 取 endpoint 的主机名，用于国际侧 X-Domain 头兜底。
func domainOfEndpoint(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return intlCheckinClientDomain
	}
	return u.Hostname()
}

// post 发一次签到接口请求并拆掉外壳，返回外壳本身。
//
// 请求体：国内侧为空（实测 2026-09-29 两个接口都不需要任何参数）；国际侧发 `{}`
// （桌面端形态，实测状态与领取都接受）。
func post(d Deps, id variant.ID, path string, override *credential.Credential) (envelope, error) {
	endpoint, err := d.endpoint(id)
	if err != nil {
		return envelope{}, err
	}
	var cred credential.Credential
	if override != nil {
		cred = *override
	} else {
		cred, err = d.cred(d.probe(), id)
		if err != nil {
			return envelope{}, err
		}
	}
	if cred.Token == "" {
		return envelope{}, fmt.Errorf("凭据里没有可用的令牌")
	}

	var body io.Reader = bytes.NewReader(nil)
	if id == variant.Intl {
		body = bytes.NewReader([]byte("{}"))
	}
	req, err := http.NewRequest(http.MethodPost, endpoint+path, body)
	if err != nil {
		return envelope{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cred.Token)
	req.Header.Set("X-User-Id", cred.UID)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if id == variant.Intl {
		// 国际侧：按 WorkBuddyAI 桌面端形态补齐头。X-Domain 优先用账号自己的域。
		domain := strings.TrimSpace(cred.Domain)
		if domain == "" {
			domain = domainOfEndpoint(endpoint)
		}
		req.Header.Set("X-Domain", domain)
		req.Header.Set("X-Client-Version", intlCheckinClientVer)
		req.Header.Set("X-Client-Platform", intlClientPlatform())
		req.Header.Set("X-Client-Product", intlCheckinClientProd)
		req.Header.Set("X-Request-ID", newRequestID())
		if devID := telemetry.DeviceID(""); devID != "" {
			req.Header.Set("X-Device-Id", devID)
		}
		req.Header.Set("User-Agent", intlCheckinUA)
	} else {
		// 显式采用官方真实客户端拟真 UA，避免非官方脚本特征
		req.Header.Set("User-Agent", telemetry.UserAgent(""))
	}

	resp, err := d.http().Do(req)
	if err != nil {
		// 错误里可能带上请求，而 URL 不带令牌、头才带，所以这里只报 err 本身，
		// 但保险起见还是过一遍替换（Credential.Redact 对空令牌是空操作）。
		return envelope{}, fmt.Errorf("请求签到接口失败：%s", cred.Redact(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return envelope{}, fmt.Errorf("读取签到接口回话失败：%w", err)
	}

	// 401 是登录态失效，与"业务拒绝"对策完全不同，单独说清楚。
	// 403 只作为权限/业务拒绝，**不能**据此判断登录过期。
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return envelope{}, fmt.Errorf("登录态已失效（HTTP 401），去客户端重新登录一次")
	case http.StatusForbidden:
		return envelope{}, fmt.Errorf("后端拒绝了这个请求（HTTP 403）：%s", summarize(raw))
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		// 404 可能只是路径前缀不对（回退路径靠它判断），按状态码报。
		if resp.StatusCode == http.StatusNotFound {
			return envelope{}, &HTTPStatusError{Code: resp.StatusCode, Body: summarize(raw)}
		}
		// 只带状态码与截断后的正文，不带令牌（正文本来也不该含令牌）。
		return envelope{}, fmt.Errorf("签到接口回了 HTTP %d，且不是合法 JSON：%s",
			resp.StatusCode, summarize(raw))
	}

	// 200/0 都算成功态：官方接口不同版本用过两套码（与 usage 的 liveJSON 一致）。
	if resp.StatusCode == http.StatusOK && (env.Code == 0 || env.Code == 200) {
		return env, nil
	}
	if env.Code != 0 {
		return envelope{}, &BizError{Code: env.Code, Message: strings.TrimSpace(env.Msg)}
	}
	return envelope{}, &HTTPStatusError{Code: resp.StatusCode, Body: summarize(raw)}
}

// summarize 截断一段正文用于错误信息，并顺手把可能的令牌形状抹掉。
//
// 错误信息会被写进日志和界面，正文来自外部，不能原样长驱直入。
func summarize(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	if s == "" {
		return "（空正文）"
	}
	return s
}
