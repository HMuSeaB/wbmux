package webui

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 多账号免费模型连通性测试 ----------
//
// 对账号池里全部账号（国内 + 国际，含主账号）当前限免的非媒体、未锁档位
// 文本模型逐条发送最小对话探针，返回每个账号、每个模型的连通结果。
//
// 只测 freeTextModelIDs 选出的限免模型（FreeNow 且非 Locked）：国内侧接口
// 不返回费率（全是 0），若按倍率挑会把付费模型当免费打，产生积分消耗。

type accountFreeModelProbe struct {
	ID               string  `json:"id"`
	Name             string  `json:"name,omitempty"`
	OK               bool    `json:"ok"`
	Err              string  `json:"err,omitempty"`
	Served           string  `json:"served,omitempty"`
	Reply            string  `json:"reply,omitempty"`
	PromptTokens     int     `json:"promptTokens,omitempty"`
	CompletionTokens int     `json:"completionTokens,omitempty"`
	Credit           float64 `json:"credit"`
	LatencyMs        int64   `json:"latencyMs,omitempty"`
}

type accountFreeProbeView struct {
	Side      string                  `json:"side"`
	ID        string                  `json:"id"`
	UID       string                  `json:"uid,omitempty"`
	Nickname  string                  `json:"nickname,omitempty"`
	Active    bool                    `json:"active,omitempty"`
	IsMain    bool                    `json:"isMain,omitempty"`
	OK        bool                    `json:"ok"` // 模型清单读取成功（不代表模型连通）
	Err       string                  `json:"err,omitempty"`
	FreeCount int                     `json:"freeCount"`
	OKCount   int                     `json:"okCount"`
	FailCount int                     `json:"failCount"`
	Models    []accountFreeModelProbe `json:"models,omitempty"`
}

type accountFreeProbeSummary struct {
	AccountCount int `json:"accountCount"`
	AccountOK    int `json:"accountOk"`
	AccountFail  int `json:"accountFail"`
	FreeModels   int `json:"freeModels"`
	OKCount      int `json:"okCount"`
	FailCount    int `json:"failCount"`
}

// probeAccountFreeModel 是 usage.ProbeFreeModel 的可替换接缝（测试注入）。
func (s *Server) probeAccountFreeModel(endpoint string, side variant.ID, cred credential.Credential, model string) usage.FreeModelProbeResult {
	if s.freeProbeFn != nil {
		return s.freeProbeFn(endpoint, side, cred, model)
	}
	return usage.ProbeFreeModel(endpoint, side, cred, model)
}

// handleAccountsProbeFree 测试账号池全部账号当前限免模型的连通性。
// POST /api/accounts/probe-free，body 可空或 {"side":"cn"|"intl","refresh":true}。
func (s *Server) handleAccountsProbeFree(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Side    string `json:"side"`
		Refresh bool   `json:"refresh"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	sideFilter := variant.ID(strings.ToLower(strings.TrimSpace(req.Side)))
	if sideFilter != "" && sideFilter != variant.CN && sideFilter != variant.Intl {
		writeErr(w, http.StatusBadRequest, "side 必须是 cn 或 intl")
		return
	}
	sides := []variant.ID{variant.CN, variant.Intl}
	if sideFilter != "" {
		sides = []variant.ID{sideFilter}
	}

	p := s.probe()
	type probeJob struct {
		side variant.ID
		acc  credential.Account
	}
	var jobs []probeJob
	for _, side := range sides {
		accounts, err := credential.ListAccounts(p, side)
		if err != nil {
			continue
		}
		for _, acc := range accounts {
			jobs = append(jobs, probeJob{side: side, acc: acc})
		}
	}

	views := make([]accountFreeProbeView, len(jobs))
	accs := make([]credential.Account, len(jobs))
	lives := make([]*usage.LiveAccount, len(jobs))

	// 第一阶段：并发拉取每个账号的实时模型清单（走 5 分钟缓存）。
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, j probeJob) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			acc := j.acc
			v := accountFreeProbeView{
				Side:     string(j.side),
				ID:       acc.ID,
				UID:      acc.UID,
				Nickname: acc.Nickname,
				Active:   acc.Active,
				IsMain:   acc.Active,
			}
			// Token 临期时先无感刷新；失败不阻塞，旧 Token 仍可能有效。
			if fresh, _, ferr := credential.EnsureFreshAccount(r.Context(), probeHTTPClient(), p, j.side, acc.ID, 2*time.Minute); ferr == nil {
				acc = fresh
			}
			accs[i] = acc
			live, lerr := s.accountLive(j.side, acc, req.Refresh)
			if lerr != nil {
				v.Err = lerr.Error()
				views[i] = v
				return
			}
			if live == nil {
				v.Err = "未获取到账号模型清单"
				views[i] = v
				return
			}
			v.OK = live.OK
			v.Err = live.Err
			if live.Nickname != "" {
				v.Nickname = live.Nickname
			}
			if live.UID != "" {
				v.UID = live.UID
			}
			lives[i] = live
			views[i] = v
		}(i, j)
	}
	wg.Wait()

	// 第二阶段：为每个账号的当前限免文本模型并发发一条最小消息探测连通性。
	type probeTask struct {
		viewIdx  int
		modelIdx int
		side     variant.ID
		cred     credential.Credential
		model    string
	}
	var tasks []probeTask
	for i, j := range jobs {
		v := &views[i]
		if !v.OK || lives[i] == nil {
			continue
		}
		byID := make(map[string]usage.LiveModel, len(lives[i].Models))
		for _, m := range lives[i].Models {
			byID[m.ID] = m
		}
		free := freeTextModelIDs(lives[i].Models)
		v.FreeCount = len(free)
		cred := credential.CredentialOfAccount(accs[i])
		for _, mid := range free {
			v.Models = append(v.Models, accountFreeModelProbe{
				ID:   mid,
				Name: byID[mid].Name,
			})
			tasks = append(tasks, probeTask{
				viewIdx:  i,
				modelIdx: len(v.Models) - 1,
				side:     j.side,
				cred:     cred,
				model:    mid,
			})
		}
	}

	var pwg sync.WaitGroup
	psem := make(chan struct{}, 6)
	for _, t := range tasks {
		pwg.Add(1)
		go func(t probeTask) {
			defer pwg.Done()
			psem <- struct{}{}
			defer func() { <-psem }()

			endpoint := s.upstreamBase()
			if t.side == variant.CN {
				endpoint = s.domesticEndpoint()
			}
			res := s.probeAccountFreeModel(endpoint, t.side, t.cred, t.model)
			views[t.viewIdx].Models[t.modelIdx] = accountFreeModelProbe{
				ID:               t.model,
				Name:             views[t.viewIdx].Models[t.modelIdx].Name,
				OK:               res.OK,
				Err:              res.Err,
				Served:           res.Served,
				Reply:            res.Reply,
				PromptTokens:     res.PromptTokens,
				CompletionTokens: res.CompletionTokens,
				Credit:           res.Credit,
				LatencyMs:        res.LatencyMs,
			}
		}(t)
	}
	pwg.Wait()

	// 汇总 + 稳定排序：国内在前、国际在后，同侧主账号排最前。
	summary := accountFreeProbeSummary{AccountCount: len(views)}
	for i := range views {
		v := &views[i]
		if v.OK {
			summary.AccountOK++
		} else {
			summary.AccountFail++
		}
		summary.FreeModels += v.FreeCount
		for _, m := range v.Models {
			if m.OK {
				v.OKCount++
				summary.OKCount++
			} else {
				v.FailCount++
				summary.FailCount++
			}
		}
	}
	sideOrder := map[string]int{"cn": 0, "intl": 1}
	sort.SliceStable(views, func(a, b int) bool {
		sa, sb := sideOrder[views[a].Side], sideOrder[views[b].Side]
		if sa != sb {
			return sa < sb
		}
		if views[a].IsMain != views[b].IsMain {
			return views[a].IsMain
		}
		return false
	})

	var note string
	switch {
	case len(views) == 0:
		note = "账号池为空：请先在概览或账号管理里添加账号"
	default:
		note = fmt.Sprintf("共测试 %d 个账号的 %d 个限免模型：%d 可用 / %d 不可用",
			summary.AccountCount, summary.FreeModels, summary.OKCount, summary.FailCount)
		if summary.AccountFail > 0 {
			note += fmt.Sprintf("；%d 个账号读取模型清单失败", summary.AccountFail)
		}
	}
	s.logf("多账号免费模型连通性测试：%s", note)
	writeJSON(w, map[string]any{
		"ok":       true,
		"accounts": views,
		"summary":  summary,
		"note":     note,
	})
}
