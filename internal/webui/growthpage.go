package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Tier == "" {
		writeErr(w, http.StatusBadRequest, "请求缺少 tier 参数")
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
	if r.ContentLength > 0 {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req)
	}

	res, err := s.AutoSimulateIntlActive(req.Model)
	if err == nil {
		// 手动和自动都记同一份，面板据此显示"今日已模拟"。
		now := time.Now()
		usage.MarkIntlSimDay(now.Format("2006-01-02"))
		// AutoSimulateIntlActive 返回 any（定时任务那边不关心具体类型），
		// 这里断言回 *growth.SimulateResult 落盘一份摘要。
		if r, ok := res.(*growth.SimulateResult); ok {
			usage.SaveIntlSimRecord(usage.IntlSimRecord{
				At:         now.Format("2006-01-02 15:04:05"),
				Model:      r.Model,
				DurationMs: r.DurationMs,
				TTFTMs:     r.TTFTMs,
				Reply:      r.Reply,
				ReportNote: r.ReportMessage,
				CreditNote: r.NextDayRewardNote,
			})
		}
	}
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

// errNoIntlCred 表示国际侧没有可用凭证——定时任务遇到它要安静跳过。
var ErrNoIntlCred = errors.New("未配置国际版账号凭证")

// AutoSimulateIntlActive 触发一次国际端模拟活跃对话，返回官方响应。
//
// HTTP 接口和每日定时任务共用这一份逻辑：定时任务没有 http.Request，
// 也要能安静失败（没配账号、没限免模型都不该打扰用户）。
func (s *Server) AutoSimulateIntlActive(model string) (any, error) {
	p := s.probe()
	c, err := s.intlCred(p)
	if err != nil || c.Token == "" {
		return nil, ErrNoIntlCred
	}

	// 候选模型：优先用户指定，其次官方限免（FreeNow / 0 积分），跳过图像视频。
	var candidates []string
	if model != "" {
		candidates = append(candidates, model)
	}
	if live := usage.LiveAccounts(p)[string(variant.Intl)]; live != nil && live.OK {
		for _, m := range live.Models {
			if !m.Locked && (m.FreeNow || m.Rate == 0) {
				idLower := strings.ToLower(m.ID)
				if !strings.Contains(idLower, "image") && !strings.Contains(idLower, "video") {
					candidates = append(candidates, m.ID)
				}
			}
		}
	}
	if len(candidates) == 0 {
		return nil, errors.New("当前没有限免模型可用")
	}

	client := growth.NewClient(s.upstreamBase())
	res, err := client.SimulateIntlActive(credential.Credential{Token: c.Token, UID: c.UID}, candidates...)
	if err != nil {
		return nil, err
	}
	usage.InvalidateLiveCache(variant.Intl)
	s.note(ProxyLogEntry{
		Level: "info",
		Model: res.Model,
		Text:  fmt.Sprintf("已成功模拟国际端今日活跃对话 (模型: %s, 耗时 %dms, 首字 %dms) · 次日跑批自动发放 +30 积分", res.Model, res.DurationMs, res.TTFTMs),
	})
	return res, nil
}

// DomesticTasksResponse 国内端成长计划全量任务与收益响应。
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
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

	id, perr := decodeOptionalAccountID(r)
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

	id, perr := decodeOptionalAccountID(r)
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

	id, perr := decodeOptionalAccountID(r)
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
func (s *Server) handleGrowthDomesticBuddyOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	var req struct {
		Count int    `json:"count"`
		ID    string `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.Count <= 0 {
		req.Count = 1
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
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.Action == "" {
		req.Action = "auto"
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
