package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/growth"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 成长任务与福利加速中心（多国内账号） ----------
//
// 原先成长任务查询/领奖/扫荡/补偿/猫咪旅行只针对当前活跃国内账号。
// 这里把同一套能力扩展到国内账号池里的每一个账号：各自用自己的凭据
// 查询、领奖、扫荡与打理；所有旧接口新增可选 id 参数（不传仍走当前账号），
// 并新增多账号总览与批量领奖/扫荡接口。

// errNoDomesticCred 表示国内侧没有可用凭证。
var errNoDomesticCred = errors.New("未检测到国内侧有效凭证")

// domesticCredForID 解析国内侧凭据：id 为空走原有活跃账号通道（兼容旧行为）；
// 指定 id 时从国内账号池取出该账号并在临期时用 RefreshToken 自动保鲜。
func (s *Server) domesticCredForID(ctx context.Context, p *variant.Probe, id string) (credential.Credential, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		cred, err := s.domesticCred(p)
		if err != nil || strings.TrimSpace(cred.Token) == "" {
			return credential.Credential{}, errNoDomesticCred
		}
		return cred, nil
	}
	acc, err := credential.FindAccount(p, variant.CN, id)
	if err != nil {
		return credential.Credential{}, err
	}
	fresh, _, ferr := credential.EnsureFreshAccount(ctx, probeHTTPClient(), p, variant.CN, acc.ID, 5*time.Minute)
	if ferr != nil || strings.TrimSpace(fresh.Token) == "" {
		if strings.TrimSpace(acc.Token) == "" {
			return credential.Credential{}, fmt.Errorf("账号「%s」Token 为空，请重新登录", nonEmpty(acc.Nickname, acc.UID, acc.ID))
		}
		return credential.CredentialOfAccount(*acc), nil
	}
	return credential.CredentialOfAccount(fresh), nil
}

// domesticAccountCredential 取指定国内账号（已从账号池取出）的最新凭据。
func (s *Server) domesticAccountCredential(ctx context.Context, acc credential.Account) (credential.Credential, error) {
	fresh, _, ferr := credential.EnsureFreshAccount(ctx, probeHTTPClient(), s.probe(), variant.CN, acc.ID, 5*time.Minute)
	if ferr != nil || strings.TrimSpace(fresh.Token) == "" {
		if strings.TrimSpace(acc.Token) == "" {
			return credential.Credential{}, fmt.Errorf("账号「%s」Token 为空，请重新登录", nonEmpty(acc.Nickname, acc.UID, acc.ID))
		}
		return credential.CredentialOfAccount(acc), nil
	}
	return credential.CredentialOfAccount(fresh), nil
}

// domesticCredForRequest 解析凭据并在失败时写出对应 HTTP 错误。
func (s *Server) domesticCredForRequest(w http.ResponseWriter, r *http.Request, p *variant.Probe, id string) (credential.Credential, bool) {
	cred, err := s.domesticCredForID(r.Context(), p, id)
	if err != nil {
		if errors.Is(err, errNoDomesticCred) {
			writeErr(w, http.StatusNotFound, "未检测到国内侧有效凭证，请先在官方客户端登录或导入凭据")
		} else {
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return credential.Credential{}, false
	}
	return cred, true
}

// decodeOptionalAccountID 从可选 JSON 请求体里读取 id（空体或 EOF 视为未指定）。
func decodeOptionalAccountID(r *http.Request) (string, error) {
	if r.Body == nil {
		return "", nil
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(req.ID), nil
}

// DomesticAccountGrowthView 是国内账号池里单个账号的成长任务概览。
type DomesticAccountGrowthView struct {
	Side            string                     `json:"side"`
	ID              string                     `json:"id"`
	UID             string                     `json:"uid"`
	Nickname        string                     `json:"nickname"`
	Active          bool                       `json:"active"`
	IsMain          bool                       `json:"isMain"`
	HasRefreshToken bool                       `json:"hasRefreshToken"`
	OK              bool                       `json:"ok"`
	Err             string                     `json:"err,omitempty"`
	TaskTotal       int                        `json:"taskTotal"`
	ClaimedCount    int                        `json:"claimedCount"`
	ClaimableCount  int                        `json:"claimableCount"`
	PendingCount    int                        `json:"pendingCount"`
	PendingCredit   int64                      `json:"pendingCredit"`
	PendingEnergy   int64                      `json:"pendingEnergy"`
	ClaimableCredit int64                      `json:"claimableCredit"`
	ClaimableEnergy int64                      `json:"claimableEnergy"`
	Compensation    *growth.CompensationStatus `json:"compensation,omitempty"`
}

// summarizeGrowthTaskList 合并常规与小程序口径任务并统计待领/待办。
func summarizeGrowthTaskList(tasksNormal, tasksMP []growth.GrowthTask) (merged []growth.GrowthTask, v DomesticAccountGrowthView) {
	taskMap := make(map[string]growth.GrowthTask, len(tasksNormal))
	order := make([]string, 0, len(tasksNormal))
	for _, t := range tasksNormal {
		if _, ok := taskMap[t.TaskCode]; !ok {
			order = append(order, t.TaskCode)
		}
		taskMap[t.TaskCode] = t
	}
	for _, t := range tasksMP {
		if _, exists := taskMap[t.TaskCode]; !exists {
			order = append(order, t.TaskCode)
			taskMap[t.TaskCode] = t
		}
	}
	merged = make([]growth.GrowthTask, 0, len(taskMap))
	for _, code := range order {
		t := taskMap[code]
		merged = append(merged, t)
		v.TaskTotal++
		if t.Claimed {
			v.ClaimedCount++
			continue
		}
		v.PendingCredit += t.Credit
		v.PendingEnergy += t.Energy
		if t.Claimable || (t.Target > 0 && t.Current >= t.Target) || t.AcceptStatus == "completed" {
			v.ClaimableCount++
			v.ClaimableCredit += t.Credit
			v.ClaimableEnergy += t.Energy
		} else {
			v.PendingCount++
		}
	}
	return merged, v
}

// fetchDomesticAccountGrowth 查询单个国内账号的任务概览与故障补偿状态。
func (s *Server) fetchDomesticAccountGrowth(ctx context.Context, acc credential.Account) DomesticAccountGrowthView {
	v := DomesticAccountGrowthView{
		Side:            string(variant.CN),
		ID:              acc.ID,
		UID:             acc.UID,
		Nickname:        nonEmpty(acc.Nickname, acc.UID, acc.ID),
		Active:          acc.Active,
		IsMain:          acc.Active,
		HasRefreshToken: strings.TrimSpace(acc.RefreshToken) != "",
	}
	cred, err := s.domesticAccountCredential(ctx, acc)
	if err != nil {
		v.Err = err.Error()
		return v
	}
	client := growth.NewClient(s.domesticEndpoint())
	tasksNormal, terr := client.ListTasks(cred, false)
	if terr != nil {
		v.Err = "拉取成长任务失败: " + terr.Error()
		return v
	}
	tasksMP, _ := client.ListTasks(cred, true)
	_, stats := summarizeGrowthTaskList(tasksNormal, tasksMP)
	stats.Side, stats.ID, stats.UID, stats.Nickname = v.Side, v.ID, v.UID, v.Nickname
	stats.Active, stats.IsMain, stats.HasRefreshToken = v.Active, v.IsMain, v.HasRefreshToken
	stats.OK = true
	if comp, cerr := client.FetchCompensationStatus(cred); cerr == nil {
		stats.Compensation = comp
	}
	return stats
}

// handleGrowthDomesticAccounts 返回国内账号池里每个账号的成长任务概览。
// GET /api/growth/domestic/accounts
func (s *Server) handleGrowthDomesticAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	p := s.probe()
	accounts, err := credential.ListAccounts(p, variant.CN)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取国内版账号池失败："+err.Error())
		return
	}
	views := make([]DomesticAccountGrowthView, len(accounts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for i, acc := range accounts {
		wg.Add(1)
		go func(i int, acc credential.Account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			views[i] = s.fetchDomesticAccountGrowth(r.Context(), acc)
		}(i, acc)
	}
	wg.Wait()
	// 当前主账号排最前，其余保持账号池顺序。
	sort.SliceStable(views, func(i, j int) bool { return views[i].IsMain && !views[j].IsMain })

	note := "每个国内账号使用自己的凭据独立查询、领奖与扫荡；点击「查看任务」可切换下方任务矩阵对应的账号。"
	if len(views) == 0 {
		note = "账号池里还没有国内版账号，可点「＋ 添加国内账号」加入（不抢占当前主账号）。"
	}
	writeJSON(w, map[string]any{
		"accounts": views,
		"count":    len(views),
		"note":     note,
	})
}

// domesticBatchAccountResult 是批量领奖/扫荡时单个国内账号的结果。
type domesticBatchAccountResult struct {
	Side           string              `json:"side"`
	ID             string              `json:"id"`
	UID            string              `json:"uid"`
	Nickname       string              `json:"nickname"`
	Active         bool                `json:"active"`
	IsMain         bool                `json:"isMain"`
	OK             bool                `json:"ok"`
	Err            string              `json:"err,omitempty"`
	TasksCompleted int                 `json:"tasksCompleted"`
	TasksSkipped   int                 `json:"tasksSkipped"`
	CreditGranted  int64               `json:"creditGranted"`
	EnergyGranted  int64               `json:"energyGranted"`
	Note           string              `json:"note,omitempty"`
	Result         *growth.SweepResult `json:"result,omitempty"`
}

// domesticBatchRequest 是批量操作的请求体。
type domesticBatchRequest struct {
	All      bool   `json:"all"`
	ID       string `json:"id"`
	Accounts []struct {
		Side string `json:"side"`
		ID   string `json:"id"`
	} `json:"accounts"`
}

// resolveDomesticBatchAccounts 根据请求解析要操作的国内账号列表。
func (s *Server) resolveDomesticBatchAccounts(p *variant.Probe, req domesticBatchRequest) ([]credential.Account, error) {
	accounts, err := credential.ListAccounts(p, variant.CN)
	if err != nil {
		return nil, fmt.Errorf("读取国内版账号池失败：%w", err)
	}
	if len(accounts) == 0 {
		// 兼容未迁移的空账号库：把当前活跃凭据当成一个虚拟默认账号。
		if cred, derr := s.domesticCred(p); derr == nil && strings.TrimSpace(cred.Token) != "" {
			return []credential.Account{{
				ID:        "default",
				Side:      string(variant.CN),
				UID:       cred.UID,
				Nickname:  nonEmpty(cred.Nickname, "当前账号"),
				Token:     cred.Token,
				Active:    true,
				Domain:    cred.Domain,
				ExpiresAt: cred.ExpiresAtMs,
			}}, nil
		}
		return nil, errors.New("账号池里还没有国内版账号，请先添加国内账号")
	}
	byID := make(map[string]credential.Account, len(accounts)*2)
	for _, acc := range accounts {
		byID[acc.ID] = acc
		if acc.UID != "" {
			byID[acc.UID] = acc
		}
	}
	var jobs []credential.Account
	seen := make(map[string]bool)
	add := func(acc credential.Account) {
		if seen[acc.ID] {
			return
		}
		seen[acc.ID] = true
		jobs = append(jobs, acc)
	}
	switch {
	case req.All:
		for _, acc := range accounts {
			add(acc)
		}
	case len(req.Accounts) > 0:
		for _, ref := range req.Accounts {
			id := strings.TrimSpace(ref.ID)
			if id == "" {
				continue
			}
			if side := strings.ToLower(strings.TrimSpace(ref.Side)); side != "" && side != string(variant.CN) {
				continue
			}
			acc, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("找不到国内账号：%s", id)
			}
			add(acc)
		}
	case strings.TrimSpace(req.ID) != "":
		acc, ok := byID[strings.TrimSpace(req.ID)]
		if !ok {
			return nil, fmt.Errorf("找不到国内账号：%s", strings.TrimSpace(req.ID))
		}
		add(acc)
	default:
		// 未指定时默认当前主账号。
		for _, acc := range accounts {
			if acc.Active {
				add(acc)
				break
			}
		}
		if len(jobs) == 0 {
			add(accounts[0])
		}
	}
	if len(jobs) == 0 {
		return nil, errors.New("没有可操作的国内账号")
	}
	return jobs, nil
}

// runDomesticBatch 为多个国内账号并发执行领奖（mode=claim）或一键扫荡（mode=sweep）。
func (s *Server) runDomesticBatch(ctx context.Context, jobs []credential.Account, mode string) []domesticBatchAccountResult {
	out := make([]domesticBatchAccountResult, len(jobs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for i, acc := range jobs {
		wg.Add(1)
		go func(i int, acc credential.Account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			res := domesticBatchAccountResult{
				Side:     string(variant.CN),
				ID:       acc.ID,
				UID:      acc.UID,
				Nickname: nonEmpty(acc.Nickname, acc.UID, acc.ID),
				Active:   acc.Active,
				IsMain:   acc.Active,
			}
			cred, cerr := s.domesticAccountCredential(ctx, acc)
			if cerr != nil {
				res.Err = cerr.Error()
				out[i] = res
				return
			}
			client := growth.NewClient(s.domesticEndpoint())
			var (
				sweepRes *growth.SweepResult
				operr    error
			)
			if mode == "sweep" {
				sweepRes, operr = client.SweepAll(cred)
			} else {
				sweepRes, operr = client.ClaimAllPending(cred)
			}
			if operr != nil {
				res.Err = operr.Error()
				out[i] = res
				return
			}
			res.OK = true
			res.Result = sweepRes
			if sweepRes != nil {
				res.TasksCompleted = sweepRes.TasksCompleted
				res.TasksSkipped = sweepRes.TasksSkipped
				res.CreditGranted = sweepRes.TotalCreditGranted
				res.EnergyGranted = sweepRes.TotalEnergyGranted
				res.Note = sweepRes.CompensationNotice
			}
			out[i] = res
		}(i, acc)
	}
	wg.Wait()
	return out
}

// summarizeDomesticBatch 汇总批量结果，并生成给界面/日志的一句话。
func summarizeDomesticBatch(mode string, results []domesticBatchAccountResult) (okCount, failed int, totalCredit, totalEnergy int64, note string) {
	actionName := "领奖"
	verb := "领取"
	if mode == "sweep" {
		actionName = "扫荡"
		verb = "扫荡"
	}
	totalTasks := 0
	for _, r := range results {
		if r.OK {
			okCount++
			totalTasks += r.TasksCompleted
			totalCredit += r.CreditGranted
			totalEnergy += r.EnergyGranted
		} else {
			failed++
		}
	}
	if okCount == 0 && failed > 0 {
		note = fmt.Sprintf("国内账号批量%s失败：%d 个账号全部失败", actionName, failed)
		appendFailureDetails := func(base string) string {
			var parts []string
			for _, r := range results {
				if !r.OK {
					parts = append(parts, fmt.Sprintf("%s：%s", r.Nickname, r.Err))
					if len(parts) >= 3 {
						break
					}
				}
			}
			if len(parts) > 0 {
				base += "（" + strings.Join(parts, "；") + "）"
			}
			return base
		}
		return 0, failed, 0, 0, appendFailureDetails(note)
	}
	note = fmt.Sprintf("国内账号批量%s：成功 %d 个账号，%s %d 项任务，入账 +%d 积分、+%d 能量",
		actionName, okCount, verb, totalTasks, totalCredit, totalEnergy)
	if failed > 0 {
		var parts []string
		for _, r := range results {
			if !r.OK {
				parts = append(parts, fmt.Sprintf("%s：%s", r.Nickname, r.Err))
				if len(parts) >= 3 {
					break
				}
			}
		}
		note += fmt.Sprintf("；%d 个账号失败", failed)
		if len(parts) > 0 {
			note += "（" + strings.Join(parts, "；") + "）"
		}
	}
	return okCount, failed, totalCredit, totalEnergy, note
}

// handleGrowthDomesticAccountsBatch 处理批量领奖 / 扫荡。
// mode = "claim" | "sweep"
func (s *Server) handleGrowthDomesticAccountsBatch(w http.ResponseWriter, r *http.Request, mode string) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req domesticBatchRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "请求体无法解析")
			return
		}
	}
	p := s.probe()
	jobs, err := s.resolveDomesticBatchAccounts(p, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	results := s.runDomesticBatch(r.Context(), jobs, mode)
	okCount, failed, credit, energy, note := summarizeDomesticBatch(mode, results)
	if credit > 0 || energy > 0 {
		usage.InvalidateLiveCache(variant.CN)
	}
	actionName := "领奖"
	if mode == "sweep" {
		actionName = "扫荡"
	}
	s.logf("成长任务（多账号批量%s）：%s", actionName, note)
	if okCount > 0 {
		s.note(ProxyLogEntry{
			Level: "info",
			Text:  "成长任务多账号" + actionName + "：" + note,
		})
	}
	writeJSON(w, map[string]any{
		"ok":      true,
		"mode":    mode,
		"results": results,
		"success": okCount,
		"failed":  failed,
		"credit":  credit,
		"energy":  energy,
		"note":    note,
	})
}

// handleGrowthDomesticAccountsClaimAll 批量领取选中/全部国内账号的已达成奖励。
// POST /api/growth/domestic/accounts/claim-all
func (s *Server) handleGrowthDomesticAccountsClaimAll(w http.ResponseWriter, r *http.Request) {
	s.handleGrowthDomesticAccountsBatch(w, r, "claim")
}

// handleGrowthDomesticAccountsSweep 批量扫荡选中/全部国内账号的待办任务。
// POST /api/growth/domestic/accounts/sweep
func (s *Server) handleGrowthDomesticAccountsSweep(w http.ResponseWriter, r *http.Request) {
	s.handleGrowthDomesticAccountsBatch(w, r, "sweep")
}
