package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func bearerToken(r *http.Request) string {
	return strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
}

func TestGrowthDomesticAccountsListAndClaim(t *testing.T) {
	var (
		mu          sync.Mutex
		taskTokens  = map[string]int{}
		claimTokens = map[string]int{}
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		tok := bearerToken(r)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v2/activity/growth/tasks":
			mu.Lock()
			taskTokens[tok]++
			mu.Unlock()
			switch tok {
			case "tok-main":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0, "msg": "ok",
					"data": map[string]any{"tasks": []map[string]any{{
						"task_code": "chat_5", "title": "主号待领任务",
						"reward_credit": 100, "reward_energy": 5,
						"target": 5, "current": 5, "accept_status": "completed", "claimable": true,
					}}},
				})
			case "tok-alt":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0, "msg": "ok",
					"data": map[string]any{"tasks": []map[string]any{
						{
							"task_code": "chat_5", "title": "备用号已领任务",
							"reward_credit": 70, "target": 5, "current": 5,
							"accept_status": "claimed", "claimed": true,
						},
						{
							"task_code": "Model_chat_GLM5.2", "title": "备用号待领任务",
							"reward_credit": 30, "reward_energy": 2,
							"target": 1, "current": 1, "accept_status": "completed", "claimable": true,
						},
					}},
				})
			default:
				http.Error(w, "bad token", http.StatusUnauthorized)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v2/billing/meter/compensation-status":
			active := tok == "tok-alt"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{
					"active": active, "claimed": false, "credit_num": 200,
					"validity_period": 1, "end_time": "2026-12-31 23:59:59",
				},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/activity/growth/tasks/") && strings.HasSuffix(r.URL.Path, "/claim"):
			mu.Lock()
			claimTokens[tok]++
			mu.Unlock()
			credit := int64(0)
			energy := int64(0)
			if tok == "tok-main" {
				credit, energy = 100, 5
			} else if tok == "tok-alt" {
				credit, energy = 30, 2
			} else {
				http.Error(w, "bad token", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{"reward_credit": credit, "reward_energy": energy},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v2/activity/growth/tasks/reward/claim":
			// ClaimReward 的兜底路径（本测试用 127.0.0.1 走首路径，不应到这里）。
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{"reward_credit": 30, "reward_energy": 2},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	env := newTestEnv(t, Options{})
	srv := env.srv
	srv.domesticEndpointFn = func() string { return ts.URL }
	p := srv.probe()
	// 旧单账号通道不应被带 id 的请求触碰。
	domesticCalls := 0
	srv.domesticCredFn = func(*variant.Probe) (credential.Credential, error) {
		domesticCalls++
		return credential.Credential{}, errNoDomesticCred
	}

	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_main", UID: "uid-main", Nickname: "主号", Token: "tok-main",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_alt", UID: "uid-alt", Nickname: "备用号", Token: "tok-alt",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, false)

	// 1) 全部国内账号成长概览：按各自 Token 查询、合并任务与补偿。
	listRes := env.do(t, http.MethodGet, "/api/growth/domestic/accounts", "", true)
	if listRes.code != http.StatusOK {
		t.Fatalf("账号成长概览应 200，得到 %d: %s", listRes.code, listRes.body)
	}
	var listed struct {
		Accounts []DomesticAccountGrowthView `json:"accounts"`
		Count    int                         `json:"count"`
	}
	listRes.decode(t, &listed)
	if listed.Count != 2 || len(listed.Accounts) != 2 {
		t.Fatalf("应列出 2 个国内账号，得到 %+v", listed)
	}
	if listed.Accounts[0].ID != "acc_main" || !listed.Accounts[0].IsMain || !listed.Accounts[0].Active {
		t.Errorf("主账号应排最前并标记 isMain：%+v", listed.Accounts[0])
	}
	if !listed.Accounts[0].OK || listed.Accounts[0].ClaimableCredit != 100 || listed.Accounts[0].ClaimableEnergy != 5 ||
		listed.Accounts[0].ClaimableCount != 1 || listed.Accounts[0].PendingCredit != 100 {
		t.Errorf("主号概览统计不对：%+v", listed.Accounts[0])
	}
	alt := listed.Accounts[1]
	if alt.ID != "acc_alt" || alt.IsMain || !alt.OK {
		t.Fatalf("备用号概览不对：%+v", alt)
	}
	if alt.TaskTotal != 2 || alt.ClaimedCount != 1 || alt.ClaimableCount != 1 ||
		alt.ClaimableCredit != 30 || alt.ClaimableEnergy != 2 || alt.PendingCredit != 30 || alt.PendingEnergy != 2 {
		t.Errorf("备用号任务统计不对：%+v", alt)
	}
	if alt.Compensation == nil || !alt.Compensation.Pending() || alt.Compensation.CreditNum != 200 {
		t.Errorf("备用号补偿状态不对：%+v", alt.Compensation)
	}
	if listed.Accounts[0].Compensation != nil && listed.Accounts[0].Compensation.Pending() {
		t.Errorf("主号补偿不应处于待领状态：%+v", listed.Accounts[0].Compensation)
	}

	// 2) 指定账号查询任务：必须用该账号自己的 Token。
	mu.Lock()
	taskTokens = map[string]int{}
	claimTokens = map[string]int{}
	mu.Unlock()
	tasksRes := env.do(t, http.MethodGet, "/api/growth/domestic/tasks?id=acc_alt", "", true)
	if tasksRes.code != http.StatusOK {
		t.Fatalf("指定账号查任务应 200，得到 %d: %s", tasksRes.code, tasksRes.body)
	}
	var tasksOut DomesticTasksResponse
	tasksRes.decode(t, &tasksOut)
	if len(tasksOut.Tasks) != 2 || tasksOut.ClaimableCredit != 30 {
		t.Errorf("备用号任务响应不对：%+v", tasksOut)
	}
	mu.Lock()
	if taskTokens["tok-alt"] == 0 || taskTokens["tok-main"] != 0 {
		t.Errorf("指定账号查任务应只用备用号 Token，统计=%v", taskTokens)
	}
	mu.Unlock()

	// 3) 指定账号单任务领奖：必须用备用号自己的 Token 调领取接口。
	claimRes := env.do(t, http.MethodPost, "/api/growth/domestic/claim",
		`{"task_code":"Model_chat_GLM5.2","id":"acc_alt"}`, true)
	if claimRes.code != http.StatusOK {
		t.Fatalf("指定账号领奖应 200，得到 %d: %s", claimRes.code, claimRes.body)
	}
	var claimOut struct {
		OK            bool  `json:"ok"`
		Claimed       bool  `json:"claimed"`
		CreditGranted int64 `json:"credit_granted"`
		EnergyGranted int64 `json:"energy_granted"`
	}
	claimRes.decode(t, &claimOut)
	if !claimOut.OK || !claimOut.Claimed || claimOut.CreditGranted != 30 || claimOut.EnergyGranted != 2 {
		t.Errorf("备用号领奖结果不对：%+v", claimOut)
	}
	mu.Lock()
	if claimTokens["tok-alt"] != 1 || claimTokens["tok-main"] != 0 {
		t.Errorf("领奖应只用备用号 Token，统计=%v", claimTokens)
	}
	claimTokens = map[string]int{}
	mu.Unlock()

	// 4) 批量领取：只处理传入的账号（备用号），不碰主号与其他账号。
	batchRes := env.do(t, http.MethodPost, "/api/growth/domestic/accounts/claim-all",
		`{"accounts":[{"side":"cn","id":"acc_alt"}]}`, true)
	if batchRes.code != http.StatusOK {
		t.Fatalf("批量领奖应 200，得到 %d: %s", batchRes.code, batchRes.body)
	}
	var batchOut struct {
		OK      bool                         `json:"ok"`
		Success int                          `json:"success"`
		Failed  int                          `json:"failed"`
		Credit  int64                        `json:"credit"`
		Energy  int64                        `json:"energy"`
		Note    string                       `json:"note"`
		Results []domesticBatchAccountResult `json:"results"`
	}
	batchRes.decode(t, &batchOut)
	if !batchOut.OK || batchOut.Success != 1 || batchOut.Failed != 0 || batchOut.Credit != 30 || batchOut.Energy != 2 {
		t.Errorf("批量领奖汇总不对：%+v", batchOut)
	}
	if len(batchOut.Results) != 1 || batchOut.Results[0].ID != "acc_alt" || !batchOut.Results[0].OK {
		t.Errorf("批量领奖应只包含备用号：%+v", batchOut.Results)
	}
	mu.Lock()
	if claimTokens["tok-alt"] != 1 || claimTokens["tok-main"] != 0 {
		t.Errorf("批量领奖只应调用备用号，统计=%v", claimTokens)
	}
	claimTokens = map[string]int{}
	mu.Unlock()

	// 5) 全部账号批量领奖：两个账号都用各自 Token 处理，合计入账 130 积分。
	allRes := env.do(t, http.MethodPost, "/api/growth/domestic/accounts/claim-all", `{"all":true}`, true)
	if allRes.code != http.StatusOK {
		t.Fatalf("全部账号批量领奖应 200，得到 %d: %s", allRes.code, allRes.body)
	}
	var allOut struct {
		Success int                          `json:"success"`
		Failed  int                          `json:"failed"`
		Credit  int64                        `json:"credit"`
		Energy  int64                        `json:"energy"`
		Results []domesticBatchAccountResult `json:"results"`
	}
	allRes.decode(t, &allOut)
	if allOut.Success != 2 || allOut.Failed != 0 || allOut.Credit != 130 || allOut.Energy != 7 {
		t.Errorf("全部账号批量领奖汇总不对：%+v", allOut)
	}
	if len(allOut.Results) != 2 {
		t.Fatalf("全部账号应返回 2 条结果：%+v", allOut.Results)
	}
	mu.Lock()
	if claimTokens["tok-main"] != 1 || claimTokens["tok-alt"] != 1 {
		t.Errorf("全部账号批量领奖应各调用一次各自 Token，统计=%v", claimTokens)
	}
	mu.Unlock()

	// 6) 不存在的账号返回 400；旧的无 id 接口仍走原活跃账号通道。
	if bad := env.do(t, http.MethodGet, "/api/growth/domestic/tasks?id=no-such", "", true); bad.code != http.StatusBadRequest {
		t.Errorf("不存在的账号应 400，得到 %d: %s", bad.code, bad.body)
	}
	if bad := env.do(t, http.MethodPost, "/api/growth/domestic/accounts/claim-all",
		`{"accounts":[{"side":"cn","id":"no-such"}]}`, true); bad.code != http.StatusBadRequest {
		t.Errorf("批量操作里不存在的账号应 400，得到 %d: %s", bad.code, bad.body)
	}
	beforeLegacy := domesticCalls
	legacy := env.do(t, http.MethodGet, "/api/growth/domestic/tasks", "", true)
	if legacy.code != http.StatusNotFound || domesticCalls <= beforeLegacy {
		t.Errorf("无 id 旧接口应仍走旧通道并返回 404，得到 %d（旧通道调用 %d→%d 次）", legacy.code, beforeLegacy, domesticCalls)
	}
}

func TestGrowthDomesticAccountsSweepBatch(t *testing.T) {
	var (
		mu         sync.Mutex
		taskTokens = map[string]int{}
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		tok := bearerToken(r)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v2/activity/growth/tasks":
			mu.Lock()
			taskTokens[tok]++
			mu.Unlock()
			if tok != "tok-sweep-a" && tok != "tok-sweep-b" {
				http.Error(w, "bad token", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{"tasks": []map[string]any{{
					"task_code": "chat_5", "title": "已领取的日常任务",
					"reward_credit": 50, "target": 5, "current": 5,
					"accept_status": "claimed", "claimed": true,
				}}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v2/billing/meter/compensation-status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{"active": false, "claimed": false, "credit_num": 0},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	env := newTestEnv(t, Options{})
	srv := env.srv
	srv.domesticEndpointFn = func() string { return ts.URL }
	p := srv.probe()
	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_sweep_a", UID: "uid-sweep-a", Nickname: "扫荡甲", Token: "tok-sweep-a",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_sweep_b", UID: "uid-sweep-b", Nickname: "扫荡乙", Token: "tok-sweep-b",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, false)

	res := env.do(t, http.MethodPost, "/api/growth/domestic/accounts/sweep", `{"all":true}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("批量扫荡应 200，得到 %d: %s", res.code, res.body)
	}
	var out struct {
		OK      bool                         `json:"ok"`
		Mode    string                       `json:"mode"`
		Success int                          `json:"success"`
		Failed  int                          `json:"failed"`
		Note    string                       `json:"note"`
		Results []domesticBatchAccountResult `json:"results"`
	}
	res.decode(t, &out)
	if !out.OK || out.Mode != "sweep" || out.Success != 2 || out.Failed != 0 {
		t.Fatalf("批量扫荡结果不对：%+v", out)
	}
	if len(out.Results) != 2 {
		t.Fatalf("应返回 2 个账号结果：%+v", out.Results)
	}
	for _, r := range out.Results {
		if !r.OK || r.TasksSkipped != 1 || r.TasksCompleted != 0 {
			t.Errorf("账号 %s 扫荡结果不对：%+v", r.ID, r)
		}
	}
	if !strings.Contains(out.Note, "成功 2 个账号") {
		t.Errorf("汇总文案不对：%q", out.Note)
	}
	mu.Lock()
	if taskTokens["tok-sweep-a"] == 0 || taskTokens["tok-sweep-b"] == 0 {
		t.Errorf("批量扫荡应分别使用两个账号自己的 Token，统计=%v", taskTokens)
	}
	mu.Unlock()
}
