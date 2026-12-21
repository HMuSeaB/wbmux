// Package multicheckin 把 wbmux 的每日签到从"当前活跃账号"扩展到多账号池。
//
// 参考 WorkBuddy Helper 的多账号签到模型：账号池里每个账号各自持有一份
// 凭据（accessToken + refreshToken），查询/领取都按账号独立发起；
// 批量签到时逐账号回报结果，已签过按幂等成功处理。
package multicheckin

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/checkin"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// Ref 指向账号池中的一个账号。
type Ref struct {
	Side string `json:"side"`
	ID   string `json:"id"`
}

// AccountStatus 是单个账号的签到状态快照。
type AccountStatus struct {
	Side            string          `json:"side"`
	ID              string          `json:"id"`
	UID             string          `json:"uid"`
	Nickname        string          `json:"nickname"`
	Active          bool            `json:"active"`
	HasRefreshToken bool            `json:"hasRefreshToken"`
	ExpiresAt       int64           `json:"expiresAt,omitempty"`
	Domain          string          `json:"domain,omitempty"`
	Checkin         *checkin.Status `json:"checkin,omitempty"`
	Err             string          `json:"err,omitempty"`
	Note            string          `json:"note,omitempty"`
}

// ClaimOutcome 是单个账号的签到领取结果。
type ClaimOutcome struct {
	Side             string          `json:"side"`
	ID               string          `json:"id"`
	UID              string          `json:"uid"`
	Nickname         string          `json:"nickname"`
	OK               bool            `json:"ok"`
	AlreadyCheckedIn bool            `json:"alreadyCheckedIn,omitempty"`
	Credit           int             `json:"credit,omitempty"`
	Message          string          `json:"message,omitempty"`
	Status           *checkin.Status `json:"status,omitempty"`
	Skipped          string          `json:"skipped,omitempty"`
	Note             string          `json:"note,omitempty"`
	Error            string          `json:"error,omitempty"`
}

func freshHTTP(deps checkin.Deps) *http.Client {
	if deps.HTTP != nil {
		return deps.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func resolveSide(s string) variant.ID {
	if s == "cn" || s == "intl" {
		return variant.ID(s)
	}
	return ""
}

// ListStatuses 查询账号池中所有账号的签到状态（国内版与国际版都走各自档位的
// 签到接口；每个账号用自己保存的凭据，不依赖当前活跃账号）。
func ListStatuses(p *variant.Probe, deps checkin.Deps) []AccountStatus {
	if deps.Probe == nil {
		deps.Probe = p
	}
	hc := freshHTTP(deps)
	var out []AccountStatus
	for _, side := range []variant.ID{variant.CN, variant.Intl} {
		accounts, err := credential.ListAccounts(p, side)
		if err != nil {
			continue
		}
		for _, a := range accounts {
			out = append(out, AccountStatus{
				Side:            string(side),
				ID:              a.ID,
				UID:             a.UID,
				Nickname:        a.Nickname,
				Active:          a.Active,
				HasRefreshToken: a.RefreshToken != "",
				ExpiresAt:       a.ExpiresAt,
				Domain:          a.Domain,
			})
		}
	}
	var wg sync.WaitGroup
	for i := range out {
		st := &out[i]
		side := resolveSide(st.Side)
		if side == "" {
			st.Note = "未知档位：" + st.Side
			continue
		}
		wg.Add(1)
		go func(st *AccountStatus, side variant.ID) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			acc, _, rerr := credential.EnsureFreshAccount(ctx, hc, p, side, st.ID, 5*time.Minute)
			if rerr != nil {
				// 刷新失败不直接判死：旧 Token 也许只是还没过期，继续试一次。
				st.Note = "Token 保鲜失败：" + rerr.Error()
				old, ferr := credential.FindAccount(p, side, st.ID)
				if ferr != nil {
					st.Err = ferr.Error()
					return
				}
				acc = *old
			}
			st.UID = acc.UID
			if acc.Nickname != "" {
				st.Nickname = acc.Nickname
			}
			cred := credential.CredentialOfAccount(acc)
			cs, err := checkin.QueryWithCred(deps, side, cred)
			if err != nil {
				st.Err = err.Error()
				return
			}
			st.Checkin = &cs
		}(st, side)
	}
	wg.Wait()
	return out
}

// Claim 对指定账号运行签到领取（幂等）。国内版与国际版账号都按各自档位走
// 签到接口；只有活动没开（active=false）时才由底层返回 skipped=inactive。
func Claim(p *variant.Probe, deps checkin.Deps, refs []Ref) []ClaimOutcome {
	if deps.Probe == nil {
		deps.Probe = p
	}
	hc := freshHTTP(deps)
	out := make([]ClaimOutcome, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		side := resolveSide(ref.Side)
		out[i] = ClaimOutcome{Side: ref.Side, ID: ref.ID}
		if side == "" || strings.TrimSpace(ref.ID) == "" {
			out[i].Error = "invalid side or missing account ID"
			continue
		}
		wg.Add(1)
		go func(idx int, ref Ref, side variant.ID) {
			defer wg.Done()
			o := &out[idx]
			acc, err := credential.FindAccount(p, side, ref.ID)
			if err != nil {
				o.Error = err.Error()
				return
			}
			o.UID = acc.UID
			o.Nickname = acc.Nickname
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			fresh, _, rerr := credential.EnsureFreshAccount(ctx, hc, p, side, acc.ID, 5*time.Minute)
			if rerr == nil {
				acc = &fresh
				o.UID = acc.UID
				if acc.Nickname != "" {
					o.Nickname = acc.Nickname
				}
			}
			cred := credential.CredentialOfAccount(*acc)
			res, err := checkin.ClaimWithCred(deps, side, cred)
			if err != nil {
				o.Error = err.Error()
				return
			}
			o.OK = true
			o.AlreadyCheckedIn = res.AlreadyCheckedIn
			o.Credit = res.Credit
			o.Message = res.Message
			o.Status = res.Status
		}(i, ref, side)
	}
	wg.Wait()
	return out
}

// AutoClaimAll 对所有账号（国内版 + 国际版）执行“先查、今天未签才领”的自动
// 签到（幂等）。已签账号会被标为 AlreadyCheckedIn 并写入 Skipped="already"，
// 不会再发领取请求。
func AutoClaimAll(p *variant.Probe, deps checkin.Deps) []ClaimOutcome {
	if deps.Probe == nil {
		deps.Probe = p
	}
	hc := freshHTTP(deps)
	type job struct {
		side variant.ID
		acc  credential.Account
	}
	var jobs []job
	var out []ClaimOutcome
	for _, side := range []variant.ID{variant.CN, variant.Intl} {
		accounts, err := credential.ListAccounts(p, side)
		if err != nil {
			// 一侧账号库读不出来不该拖累另一侧，如实记一条失败。
			out = append(out, ClaimOutcome{Side: string(side), Error: err.Error()})
			continue
		}
		for _, acc := range accounts {
			jobs = append(jobs, job{side: side, acc: acc})
		}
	}
	outcomes := make([]ClaimOutcome, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		outcomes[i] = ClaimOutcome{
			Side:     string(j.side),
			ID:       j.acc.ID,
			UID:      j.acc.UID,
			Nickname: j.acc.Nickname,
		}
		wg.Add(1)
		go func(idx int, j job) {
			defer wg.Done()
			o := &outcomes[idx]
			acc := j.acc
			side := j.side
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			fresh, _, rerr := credential.EnsureFreshAccount(ctx, hc, p, side, acc.ID, 5*time.Minute)
			if rerr == nil {
				acc = fresh
				o.UID = acc.UID
				if acc.Nickname != "" {
					o.Nickname = acc.Nickname
				}
			}
			cred := credential.CredentialOfAccount(acc)
			st, err := checkin.QueryWithCred(deps, side, cred)
			if err != nil {
				o.Error = "查询失败：" + err.Error()
				return
			}
			if !st.Active {
				o.OK = true
				o.Skipped = "inactive"
				o.Note = "该账号没有开签到活动"
				o.Status = &st
				return
			}
			if st.TodayCheckedIn {
				o.OK = true
				o.AlreadyCheckedIn = true
				o.Skipped = "already"
				o.Message = "今日已签（连签 " + strconv.Itoa(st.StreakDays) + " 天）"
				o.Status = &st
				return
			}
			res, err := checkin.ClaimWithCred(deps, side, cred)
			if err != nil {
				o.Error = err.Error()
				return
			}
			o.OK = true
			o.AlreadyCheckedIn = res.AlreadyCheckedIn
			o.Credit = res.Credit
			o.Message = res.Message
			o.Status = res.Status
			if o.Message == "" {
				if res.AlreadyCheckedIn {
					o.Message = "刚好已签过，本次未重复领取"
				} else if res.Credit > 0 {
					o.Message = "已领取 " + strconv.Itoa(res.Credit) + " 积分"
				} else {
					o.Message = "领取成功（未回报积分数）"
				}
			}
		}(i, j)
	}
	wg.Wait()
	return append(out, outcomes...)
}
