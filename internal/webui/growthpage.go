package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/growth"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// domesticCred 读取国内侧当前账号的凭证。
func (s *Server) domesticCred(p *variant.Probe) (credential.Credential, error) {
	if s.domesticCredFn != nil {
		return s.domesticCredFn(p)
	}
	if exe := strings.TrimSpace(s.opts.HostExe); exe != "" {
		return credential.ResolveWith(p, variant.CN, exe)
	}
	return credential.Resolve(p, variant.CN)
}

// domesticEndpoint 返回国内版 API 端点根地址。
func (s *Server) domesticEndpoint() string {
	if s.domesticEndpointFn != nil {
		return s.domesticEndpointFn()
	}
	b, err := variant.Get(variant.CN)
	if err == nil && b.Endpoint != "" {
		return strings.TrimRight(b.Endpoint, "/")
	}
	return "https://copilot.tencent.com"
}

// handleGrowthStreak 读取国际端账号的成长中心连续活跃打卡与阶梯积分状态。
// 默认读当前活跃国际账号；可用 ?id=<账号ID或UID> 指定账号池里的某个国际账号。
func (s *Server) handleGrowthStreak(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	p := s.probe()
	cred, err := s.intlCredForID(r.Context(), p, strings.TrimSpace(r.URL.Query().Get("id")))
	if err != nil {
		if errors.Is(err, ErrNoIntlCred) {
			writeErr(w, http.StatusNotFound, "未配置国际版账号凭证")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	client := growth.NewClient(s.upstreamBase())
	streak, err := client.FetchStreak(cred)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "读取成长中心状态失败: "+err.Error())
		return
	}
	writeJSON(w, streak)
}

// intlCredForID 解析国际侧凭据：id 为空走原有活跃账号通道；指定 id 时从国际
// 账号池取出该账号并顺带做临期刷新。
func (s *Server) intlCredForID(ctx context.Context, p *variant.Probe, id string) (credential.Credential, error) {
	if id == "" {
		c, err := s.intlCred(p)
		if err != nil || c.Token == "" {
			return credential.Credential{}, ErrNoIntlCred
		}
		return credential.Credential{Token: c.Token, UID: c.UID}, nil
	}
	acc, err := credential.FindAccount(p, variant.Intl, id)
	if err != nil {
		return credential.Credential{}, err
	}
	fresh, err := s.intlAccountCredential(ctx, *acc)
	if err != nil {
		return credential.Credential{}, err
	}
	return credential.CredentialOfAccount(fresh), nil
}

// handleGrowthRedeem 兑换国际端连续活跃里程碑阶梯积分奖励（如 14d / 28d）。
func (s *Server) handleGrowthRedeem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Tier string `json:"tier"`
		ID   string `json:"id"`
		Side string `json:"side"`
	}
	if err := decodeMutationBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	if strings.TrimSpace(req.Tier) == "" {
		writeErr(w, http.StatusBadRequest, "请求缺少 tier 参数")
		return
	}
	if req.Side != "" && req.Side != string(variant.Intl) {
		writeErr(w, http.StatusBadRequest, "国际端里程碑兑换仅支持 side=intl")
		return
	}

	p := s.probe()
	cred, err := s.intlCredForID(r.Context(), p, strings.TrimSpace(req.ID))
	if err != nil {
		if errors.Is(err, ErrNoIntlCred) {
			writeErr(w, http.StatusNotFound, "未配置国际版账号凭证")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	client := growth.NewClient(s.upstreamBase())
	granted, err := client.RedeemTier(cred, req.Tier)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	usage.InvalidateLiveCache(variant.Intl)
	s.note(ProxyLogEntry{
		Level: "info",
		Text:  fmt.Sprintf("已成功兑换国际端成长中心「%s」里程碑奖励，获得 %d 积分！", req.Tier, granted),
	})

	writeJSON(w, map[string]any{
		"ok":      true,
		"tier":    req.Tier,
		"granted": granted,
		"id":      strings.TrimSpace(req.ID),
	})
}

// handleGrowthIntlSimulateActive 处理国际端“一键模拟今日活跃会话”请求。
// 写操作（发起会话与遥测上报，闭环官方活跃判定，次日官方跑批发放 +30 积分奖励）。
func (s *Server) handleGrowthIntlSimulateActive(w http.ResponseWriter, r *http.Request) {
	// GET 返回"今天跑过没"，与 POST 共用一条路由：
	// 面板要能显示自动任务的结果，不然定时跑的完全不可见
	// （2026-11-21 用户反馈"看不出今天国际版活跃了没"）。
	if r.Method == http.MethodGet {
		st := usage.QueryIntlSimStatus()
		writeJSON(w, struct {
			usage.IntlSimStatus
			Last *usage.IntlSimRecord `json:"last,omitempty"`
		}{st, usage.ReadIntlSimRecord()})
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET / POST")
		return
	}

	var req struct {
		Model string `json:"model"`
	}
	if err := decodeOptionalMutationBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}

	res, err := s.AutoSimulateIntlActive(req.Model)
	if err != nil {
		if errors.Is(err, ErrNoIntlCred) {
			writeErr(w, http.StatusNotFound, "未配置国际版账号凭证，请先登录国际版账号")
			return
		}
		s.note(ProxyLogEntry{Level: "bad", Text: "国际版模拟活跃对话失败: " + err.Error()})
		writeErr(w, http.StatusBadGateway, "模拟活跃对话失败: "+err.Error())
		return
	}
	writeJSON(w, res)
}

var ErrNoIntlCred = errors.New("未配置国际版账号凭证")

// AutoSimulateIntlActive 为当前主国际账号（无主账号时取账号池第一个）
// 触发一次模拟活跃对话。HTTP 接口与旧调用方共用；走 simulateIntlAccount 的
// per-account 预留，今日已完成或与定时任务撞车时不重复发起真实会话。
func (s *Server) AutoSimulateIntlActive(model string) (any, error) {
	accounts, err := credential.ListAccounts(s.probe(), variant.Intl)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		// 账号池为空时退回桌面端当前国际凭据（旧单账号路径），
		// 同样走预留 + 成功后标记，今日已完成不重复发起。
		c, cerr := s.intlCred(s.probe())
		if cerr != nil || strings.TrimSpace(c.Token) == "" {
			return nil, ErrNoIntlCred
		}
		today := time.Now().Format("2006-01-02")
		alreadyDone, release := usage.ReserveIntlSimAccount("", c.UID, today, true)
		if alreadyDone {
			out := &growth.SimulateResult{
				OK:                true,
				ReportMessage:     "今日已完成模拟活跃，无需重复执行",
				NextDayRewardNote: "模拟对话已完成，次日官方跑批自动发放 +30 积分。",
			}
			if rec := usage.ReadIntlSimRecord(); rec != nil {
				out.Model = rec.Model
				out.DurationMs = rec.DurationMs
				out.TTFTMs = rec.TTFTMs
				out.Reply = rec.Reply
			}
			return out, nil
		}
		defer release()
		var candidates []string
		if m := strings.TrimSpace(model); m != "" {
			candidates = append(candidates, m)
		}
		client := growth.NewClient(s.upstreamBase())
		sim, serr := client.SimulateIntlActive(credential.Credential{Token: c.Token, UID: c.UID}, candidates...)
		if serr != nil {
			return nil, serr
		}
		usage.MarkIntlSimDay(today)
		usage.SaveIntlSimRecord(usage.IntlSimRecord{
			At:         time.Now().Format("2006-01-02 15:04:05"),
			Model:      sim.Model,
			DurationMs: sim.DurationMs,
			TTFTMs:     sim.TTFTMs,
			Reply:      sim.Reply,
			ReportNote: sim.ReportMessage,
			CreditNote: sim.NextDayRewardNote,
		})
		usage.InvalidateLiveCache(variant.Intl)
		s.note(ProxyLogEntry{
			Level: "info",
			Model: sim.Model,
			Text: fmt.Sprintf("已成功模拟国际端今日活跃对话 (模型: %s, 耗时 %dms, 首字 %dms) · 次日跑批自动发放 +30 积分",
				sim.Model, sim.DurationMs, sim.TTFTMs),
		})
		return sim, nil
	}
	acc := accounts[0]
	for _, a := range accounts {
		if a.Active {
			acc = a
			break
		}
	}
	res, sim := s.simulateIntlAccount(context.Background(), acc, model, true)
	if res.Skipped != "" {
		// 今日已完成：回显上次记录，不再发起会话。
		out := &growth.SimulateResult{
			OK:                true,
			ReportMessage:     "今日已完成模拟活跃，无需重复执行",
			NextDayRewardNote: "模拟对话已完成，次日官方跑批自动发放 +30 积分。",
		}
		if rec := usage.ReadIntlSimRecord(); rec != nil {
			out.Model = rec.Model
			out.DurationMs = rec.DurationMs
			out.TTFTMs = rec.TTFTMs
			out.Reply = rec.Reply
			if rec.ReportNote != "" {
				out.ReportMessage = rec.ReportNote
			}
			if rec.CreditNote != "" {
				out.NextDayRewardNote = rec.CreditNote
			}
		}
		return out, nil
	}
	if !res.OK || sim == nil {
		if res.Err != "" {
			return nil, errors.New(res.Err)
		}
		return nil, errors.New("模拟活跃失败")
	}
	if !acc.Active {
		// simulateIntlAccount 只为 Active 账号写旧单账号状态；这里补齐面板回显。
		today := time.Now().Format("2006-01-02")
		usage.MarkIntlSimDay(today)
		usage.SaveIntlSimRecord(usage.IntlSimRecord{
			At:         time.Now().Format("2006-01-02 15:04:05"),
			Model:      sim.Model,
			DurationMs: sim.DurationMs,
			TTFTMs:     sim.TTFTMs,
			Reply:      sim.Reply,
			ReportNote: sim.ReportMessage,
			CreditNote: sim.NextDayRewardNote,
		})
	}
	return sim, nil
}

type DomesticTasksResponse struct {
	Tasks              []growth.GrowthTask        `json:"tasks"`
	Items              []growth.GrowthTask        `json:"items"`
	PotentialCredit    int64                      `json:"potential_credit"`
	TotalCreditPending int64                      `json:"totalCreditPending"`
	PotentialEnergy    int64                      `json:"potential_energy"`
	TotalEnergyPending int64                      `json:"totalEnergyPending"`
	ClaimableCredit    int64                      `json:"claimable_credit"`
	ClaimableEnergy    int64                      `json:"claimable_energy"`
	Compensation       *growth.CompensationStatus `json:"compensation,omitempty"`
}

// handleGrowthDomesticTasks 查询国内侧全量成长计划任务状态与官方故障补偿。
func (s *Server) handleGrowthDomesticTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}

	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, strings.TrimSpace(r.URL.Query().Get("id")))
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())

	// 1. 双口径拉取并去重合并
	tasksNormal, terr := client.ListTasks(cred, false)
	if terr != nil {
		writeErr(w, http.StatusBadGateway, "拉取成长任务失败: "+terr.Error())
		return
	}
	tasksMP, _ := client.ListTasks(cred, true)

	taskMap := make(map[string]growth.GrowthTask)
	for _, t := range tasksNormal {
		taskMap[t.TaskCode] = t
	}
	for _, t := range tasksMP {
		if _, exists := taskMap[t.TaskCode]; !exists {
			taskMap[t.TaskCode] = t
		}
	}

	tasks := make([]growth.GrowthTask, 0, len(taskMap))
	var potentialCredit, potentialEnergy, claimableCredit, claimableEnergy int64
	for _, t := range taskMap {
		tasks = append(tasks, t)
		if !t.Claimed {
			potentialCredit += t.Credit
			potentialEnergy += t.Energy
		}
		if t.Claimable && !t.Claimed {
			claimableCredit += t.Credit
			claimableEnergy += t.Energy
		}
	}

	// 2. 检测官方限时故障补偿
	comp, _ := client.FetchCompensationStatus(cred)

	writeJSON(w, DomesticTasksResponse{
		Tasks:              tasks,
		Items:              tasks,
		PotentialCredit:    potentialCredit,
		TotalCreditPending: potentialCredit,
		PotentialEnergy:    potentialEnergy,
		TotalEnergyPending: potentialEnergy,
		ClaimableCredit:    claimableCredit,
		ClaimableEnergy:    claimableEnergy,
		Compensation:       comp,
	})
}

// handleGrowthDomesticCompensation 查询官方故障补偿状态。
func (s *Server) handleGrowthDomesticCompensation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	p := s.probe()
	cred, cerr := s.domesticCredForID(r.Context(), p, strings.TrimSpace(r.URL.Query().Get("id")))
	if cerr != nil || cred.Token == "" {
		writeJSON(w, map[string]any{"hasPending": false})
		return
	}
	client := growth.NewClient(s.domesticEndpoint())
	comp, err := client.FetchCompensationStatus(cred)
	if err != nil || comp == nil || !comp.Pending() {
		writeJSON(w, map[string]any{"hasPending": false})
		return
	}
	writeJSON(w, map[string]any{
		"hasPending": true,
		"rewards":    fmt.Sprintf("+%d 积分", comp.CreditNum),
		"desc":       fmt.Sprintf("官方服务异常补偿礼包（有效截止至：%s）", comp.EndTime),
	})
}

// handleGrowthDomesticRun 单任务自动化触发执行与领奖闭环。
func (s *Server) handleGrowthDomesticRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	var req struct {
		TaskCode      string `json:"task_code"`
		Code          string `json:"code"`
		TaskCodeCamel string `json:"taskCode"`
		ID            string `json:"id"`
	}
	if err := decodeMutationBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求解析失败")
		return
	}
	taskCode := req.TaskCode
	if taskCode == "" {
		taskCode = req.Code
	}
	if taskCode == "" {
		taskCode = req.TaskCodeCamel
	}
	if taskCode == "" {
		writeErr(w, http.StatusBadRequest, "请求缺少 taskCode 参数")
		return
	}

	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, req.ID)
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())
	res, err := client.RunTask(cred, taskCode)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}

	if res.Claimed && (res.CreditGranted > 0 || res.EnergyGranted > 0) {
		s.note(ProxyLogEntry{
			Level: "info",
			Text:  fmt.Sprintf("成长任务「%s」自动达成并入账：+%d 积分, +%d 能量！", res.Title, res.CreditGranted, res.EnergyGranted),
		})
	}

	writeJSON(w, res)
}

// handleGrowthDomesticClaim 单任务快速领奖接口（仅针对已达标任务，不执行任何消耗性任务动作）。
func (s *Server) handleGrowthDomesticClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	var req struct {
		TaskCode      string `json:"task_code"`
		Code          string `json:"code"`
		TaskCodeCamel string `json:"taskCode"`
		ID            string `json:"id"`
	}
	if err := decodeMutationBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求解析失败")
		return
	}
	taskCode := req.TaskCode
	if taskCode == "" {
		taskCode = req.Code
	}
	if taskCode == "" {
		taskCode = req.TaskCodeCamel
	}
	if taskCode == "" {
		writeErr(w, http.StatusBadRequest, "请求缺少 taskCode 参数")
		return
	}

	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, req.ID)
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())
	isMP := growth.IsMPTask(taskCode)
	credit, energy, err := client.ClaimReward(cred, taskCode, isMP)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "领取奖励失败: "+err.Error())
		return
	}

	if credit > 0 || energy > 0 {
		s.note(ProxyLogEntry{
			Level: "info",
			Text:  fmt.Sprintf("成长任务「%s」奖励已领取入账：+%d 积分, +%d 能量！", taskCode, credit, energy),
		})
	}

	writeJSON(w, map[string]any{
		"ok":             true,
		"task_code":      taskCode,
		"claimed":        true,
		"credit_granted": credit,
		"energy_granted": energy,
		"message":        fmt.Sprintf("奖励已成功入账（+%dc +%de）", credit, energy),
	})
}

// handleGrowthDomesticClaimAll 一键全量领取当前所有已达成未领取的奖励。
func (s *Server) handleGrowthDomesticClaimAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	id, perr := decodeOptionalAccountID(w, r)
	if perr != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, id)
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())
	res, err := client.ClaimAllPending(cred)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "一键领取奖励失败: "+err.Error())
		return
	}

	if res.TotalCreditGranted > 0 || res.TotalEnergyGranted > 0 {
		s.note(ProxyLogEntry{
			Level: "info",
			Text: fmt.Sprintf("已一键领取全部已达成奖励！共入账 %d 项，累计 +%d 积分，+%d 能量！",
				res.TasksCompleted, res.TotalCreditGranted, res.TotalEnergyGranted),
		})
	}

	writeJSON(w, res)
}

// handleGrowthDomesticSweep 一键自动扫荡全部待办任务并领奖。
func (s *Server) handleGrowthDomesticSweep(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	id, perr := decodeOptionalAccountID(w, r)
	if perr != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, id)
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())
	sweepRes, err := client.SweepAll(cred)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "扫荡任务执行失败: "+err.Error())
		return
	}

	if sweepRes.TotalCreditGranted > 0 || sweepRes.TotalEnergyGranted > 0 {
		s.note(ProxyLogEntry{
			Level: "info",
			Text: fmt.Sprintf("成长任务一键扫荡完成！共达成 %d 项任务，累计获得 %d 积分与 %d 能量！",
				sweepRes.TasksCompleted, sweepRes.TotalCreditGranted, sweepRes.TotalEnergyGranted),
		})
	}

	writeJSON(w, sweepRes)
}

// handleGrowthDomesticCompensationClaim 手动/单独领取官方故障补偿。
func (s *Server) handleGrowthDomesticCompensationClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	id, perr := decodeOptionalAccountID(w, r)
	if perr != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, id)
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())
	granted, err := client.ClaimCompensation(cred)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	s.note(ProxyLogEntry{
		Level: "info",
		Text:  fmt.Sprintf("官方服务异常补偿已成功领入账号，获得 %d 积分！", granted),
	})

	writeJSON(w, map[string]any{
		"ok":      true,
		"granted": granted,
	})
}

// handleGrowthDomesticBuddy 获取用户当前佩戴的 Buddy 及旅行状态。
func (s *Server) handleGrowthDomesticBuddy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}

	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, strings.TrimSpace(r.URL.Query().Get("id")))
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())
	buddy, berr := client.FetchBuddyInfo(cred)
	if berr != nil {
		// 容错处理
		buddy = nil
	}
	travel, _ := client.FetchTravelStatus(cred)
	energyBalance, _ := client.FetchEnergyBalance(cred)

	writeJSON(w, map[string]any{
		"ok":             true,
		"buddy":          buddy,
		"travel":         travel,
		"energy_balance": energyBalance,
	})
}

// handleGrowthDomesticBuddyOpen 开启指定数量的能量盲盒。
// decodeMutationBody 严格解析必须为 JSON 对象的写操作请求体：拒绝空体、null、未知字段及尾部垃圾数据，
// 防止解码异常或拼错字段名时静默回退到当前主账号执行。
func decodeMutationBody(w http.ResponseWriter, r *http.Request, out any) error {
	if r.Body == nil {
		return errors.New("缺少请求体")
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	if err != nil {
		return err
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("请求体必须是 JSON 对象")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("请求体包含多余尾部数据")
	}
	return nil
}

// decodeOptionalMutationBody 允许兼容旧调用的完全空请求体，但只要携带了任何非空白字符，
// 就严格按 decodeMutationBody 校验（拒绝 null、非对象、未知字段及尾部垃圾数据）。
func decodeOptionalMutationBody(w http.ResponseWriter, r *http.Request, out any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	if err != nil {
		return err
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] != '{' {
		return errors.New("请求体必须是 JSON 对象")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("请求体包含多余尾部数据")
	}
	return nil
}

func (s *Server) handleGrowthDomesticBuddyOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	var req struct {
		Count int    `json:"count"`
		ID    string `json:"id"`
	}
	if err := decodeMutationBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	if req.Count <= 0 {
		writeErr(w, http.StatusBadRequest, "开启盲盒数量必须大于 0")
		return
	}
	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, req.ID)
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())
	res, err := client.OpenBlindBox(cred, req.Count)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "开启盲盒失败: "+err.Error())
		return
	}

	var names []string
	for _, b := range res.Results {
		names = append(names, fmt.Sprintf("%s(%s)", b.Name, b.Rarity))
	}

	s.note(ProxyLogEntry{
		Level: "info",
		Text:  fmt.Sprintf("成功开启 %d 个专属 Buddy 盲盒！开出猫咪：%s", res.Count, strings.Join(names, "、")),
	})

	writeJSON(w, map[string]any{
		"ok":      true,
		"count":   res.Count,
		"results": res.Results,
		"message": fmt.Sprintf("成功开启 %d 只盲盒！开出：%s", res.Count, strings.Join(names, "、")),
	})
}

// handleGrowthDomesticBuddyTravel 进行猫猫旅行操作（depart 出发 / claim 领奖 / auto 自动打理）。
func (s *Server) handleGrowthDomesticBuddyTravel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	var req struct {
		Action     string `json:"action"` // auto, depart, claim
		LocationID int    `json:"location_id"`
		ID         string `json:"id"`
	}
	if err := decodeMutationBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	if req.Action != "auto" && req.Action != "depart" && req.Action != "claim" {
		writeErr(w, http.StatusBadRequest, "不支持的旅行动作（仅允许 auto / depart / claim）")
		return
	}

	p := s.probe()
	cred, ok := s.domesticCredForRequest(w, r, p, req.ID)
	if !ok {
		return
	}

	client := growth.NewClient(s.domesticEndpoint())

	var message string
	switch req.Action {
	case "depart":
		st, err := client.DepartTravel(cred, req.LocationID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "派遣旅行失败: "+err.Error())
			return
		}
		locName := "咖啡馆"
		if st.Location != nil {
			locName = st.Location.Name
		}
		message = fmt.Sprintf("猫猫已启程前往「%s」旅行！", locName)

	case "claim":
		credit, err := client.ClaimTravelReward(cred)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "领取旅行奖励失败: "+err.Error())
			return
		}
		message = fmt.Sprintf("已成功领取旅行明信片，获得 +%d 积分奖励！", credit)

	case "auto":
		msg, err := client.AutoTravelSweep(cred)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "自动打理失败: "+err.Error())
			return
		}
		message = msg

	default:
		writeErr(w, http.StatusBadRequest, "不支持的 action: "+req.Action)
		return
	}

	newStatus, _ := client.FetchTravelStatus(cred)
	s.note(ProxyLogEntry{
		Level: "info",
		Text:  "Buddy 旅行打理：" + message,
	})

	if s.growthGuardian != nil {
		s.growthGuardian.TriggerNow()
	}

	writeJSON(w, map[string]any{
		"ok":      true,
		"message": message,
		"travel":  newStatus,
	})
}

// handleGrowthDomesticGuardian 返回猫咪旅行自适应后台守护器的运行快照。
func (s *Server) handleGrowthDomesticGuardian(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}

	if s.growthGuardian == nil {
		writeJSON(w, map[string]any{"running": false})
		return
	}
	writeJSON(w, s.growthGuardian.GetStatus())
}

// handleGrowthDomesticGuardianTrigger 立即唤醒守护器执行打理巡检。
func (s *Server) handleGrowthDomesticGuardianTrigger(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	if s.growthGuardian == nil {
		writeErr(w, http.StatusServiceUnavailable, "守护器未就绪")
		return
	}
	s.growthGuardian.TriggerNow()
	writeJSON(w, map[string]any{
		"ok":      true,
		"message": "已成功唤醒守护器执行打理巡检",
		"status":  s.growthGuardian.GetStatus(),
	})
}
