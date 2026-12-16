package growth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
)

func TestTravelGuardian_Decisions(t *testing.T) {
	var (
		statusCalls  atomic.Int32
		claimCalls   atomic.Int32
		departCalls  atomic.Int32
		currentState = "arrived"
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/activity/growth/buddy/travel/status":
			statusCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "OK",
				"data": map[string]any{
					"state":      currentState,
					"buddy_id":   1001,
					"arrive_at":  time.Now().Unix() + 1800,
					"server_now": time.Now().Unix(),
				},
			})
		case "/activity/growth/buddy/travel/claim":
			claimCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "OK",
				"data": map[string]any{
					"reward_credit": 8,
				},
			})
		case "/activity/growth/buddy/travel/depart":
			departCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "OK",
				"data": map[string]any{
					"state":      "traveling",
					"arrive_at":  time.Now().Unix() + 1800,
					"server_now": time.Now().Unix(),
					"location": map[string]any{
						"id":   1,
						"name": "咖啡馆",
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	var notes []string
	cfg := GuardianConfig{
		Endpoint: ts.URL,
		CredGetter: func() (credential.Credential, error) {
			return credential.Credential{Token: "test-token", UID: "uid-1"}, nil
		},
		OnNote: func(level, text string) {
			notes = append(notes, text)
		},
		MinInterval:    10 * time.Millisecond,
		MaxInterval:    100 * time.Millisecond,
		AutoDailySweep: false,
	}

	guardian := NewTravelGuardian(cfg)

	// 1. 测试 arrived 状态：应当自动 Claim 领奖并自动 Depart 重新出发
	currentState = "arrived"
	wait := guardian.checkOnce(context.Background())
	if wait < 10*time.Millisecond {
		t.Fatalf("expected wait >= minInterval, got %v", wait)
	}

	if claimCalls.Load() != 1 {
		t.Errorf("expected 1 claim call, got %d", claimCalls.Load())
	}
	if departCalls.Load() != 1 {
		t.Errorf("expected 1 depart call, got %d", departCalls.Load())
	}

	st := guardian.GetStatus()
	if st.TotalHarvests != 1 {
		t.Errorf("expected TotalHarvests=1, got %d", st.TotalHarvests)
	}
	if st.TotalHarvestCredits != 8 {
		t.Errorf("expected TotalHarvestCredits=8, got %d", st.TotalHarvestCredits)
	}
	if len(notes) == 0 {
		t.Errorf("expected note logged, got 0")
	}

	// 2. 测试 idle 状态：应当自动 Depart 出发
	currentState = "idle"
	guardian.checkOnce(context.Background())
	if departCalls.Load() != 2 {
		t.Errorf("expected 2 depart calls after idle, got %d", departCalls.Load())
	}

	// 3. 测试 traveling 状态：应当休眠且不调用 claim/depart
	currentState = "traveling"
	guardian.checkOnce(context.Background())
	if claimCalls.Load() != 1 {
		t.Errorf("claim calls should remain 1, got %d", claimCalls.Load())
	}
	if departCalls.Load() != 2 {
		t.Errorf("depart calls should remain 2, got %d", departCalls.Load())
	}
}

func TestTravelGuardian_StartAndCancel(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"msg":  "OK",
			"data": map[string]any{
				"state":      "traveling",
				"arrive_at":  time.Now().Unix() + 10,
				"server_now": time.Now().Unix(),
			},
		})
	}))
	defer ts.Close()

	cfg := GuardianConfig{
		Endpoint: ts.URL,
		CredGetter: func() (credential.Credential, error) {
			return credential.Credential{Token: "test-token", UID: "uid-1"}, nil
		},
		MinInterval:    20 * time.Millisecond,
		MaxInterval:    50 * time.Millisecond,
		AutoDailySweep: false,
	}

	guardian := NewTravelGuardian(cfg)
	ctx, cancel := context.WithCancel(context.Background())

	doneCh := make(chan struct{})
	go func() {
		guardian.Start(ctx)
		close(doneCh)
	}()

	// 等待启动
	time.Sleep(30 * time.Millisecond)
	if !guardian.GetStatus().Running {
		t.Errorf("expected guardian to be running")
	}

	// 触发立即唤醒测试
	guardian.TriggerNow()
	time.Sleep(20 * time.Millisecond)

	// 取消上下文
	cancel()

	select {
	case <-doneCh:
		// 成功退出
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("guardian failed to exit on context cancellation")
	}

	if guardian.GetStatus().Running {
		t.Errorf("expected guardian to stop running")
	}
}

func guardianBearer(r *http.Request) string {
	return strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
}

func TestTravelGuardian_MultiAccounts(t *testing.T) {
	var (
		mu           sync.Mutex
		claimTokens  = map[string]int{}
		departTokens = map[string]int{}
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		tok := guardianBearer(r)
		switch r.URL.Path {
		case "/activity/growth/buddy/travel/status":
			state := "traveling"
			if tok == "tok-ga" {
				state = "arrived"
			} else if tok == "tok-gb" {
				state = "idle"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "OK",
				"data": map[string]any{
					"state": state, "buddy_id": 1,
					"arrive_at":  time.Now().Unix() + 1800,
					"server_now": time.Now().Unix(),
				},
			})
		case "/activity/growth/buddy/travel/claim":
			mu.Lock()
			claimTokens[tok]++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "OK",
				"data": map[string]any{"reward_credit": 8},
			})
		case "/activity/growth/buddy/travel/depart":
			mu.Lock()
			departTokens[tok]++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "OK",
				"data": map[string]any{
					"state":      "traveling",
					"arrive_at":  time.Now().Unix() + 1800,
					"server_now": time.Now().Unix(),
					"location":   map[string]any{"id": 1, "name": "咖啡馆"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	var (
		noteMu sync.Mutex
		notes  []string
	)
	guardian := NewTravelGuardian(GuardianConfig{
		Endpoint: ts.URL,
		CredGetter: func() (credential.Credential, error) {
			t.Errorf("配置了 AccountsGetter 后不应再调用单账号 CredGetter")
			return credential.Credential{Token: "should-not-use"}, nil
		},
		AccountsGetter: func() []GuardianAccount {
			return []GuardianAccount{
				{ID: "acc_ga", Name: "守护甲", Cred: credential.Credential{Token: "tok-ga", UID: "uid-ga"}},
				{ID: "acc_gb", Name: "守护乙", Cred: credential.Credential{Token: "tok-gb", UID: "uid-gb"}},
			}
		},
		OnNote: func(level, text string) {
			noteMu.Lock()
			notes = append(notes, text)
			noteMu.Unlock()
		},
		MinInterval:    10 * time.Millisecond,
		MaxInterval:    100 * time.Millisecond,
		AutoDailySweep: false,
	})

	guardian.checkOnce(context.Background())

	st := guardian.GetStatus()
	if st.AccountCount != 2 || len(st.Accounts) != 2 {
		t.Fatalf("守护器应记录 2 个账号，得到 %+v", st)
	}
	if st.TotalHarvests != 1 || st.TotalHarvestCredits != 8 {
		t.Errorf("聚合收割统计不对：%+v", st)
	}
	if st.LastState != "multi" {
		t.Errorf("两账号状态不同应汇总为 multi，得到 %q", st.LastState)
	}
	byID := map[string]GuardianAccountStatus{}
	for _, a := range st.Accounts {
		byID[a.ID] = a
	}
	ga, gb := byID["acc_ga"], byID["acc_gb"]
	if ga.Name != "守护甲" || ga.State != "arrived" || ga.Action != "harvest_and_depart" || ga.TotalHarvests != 1 || ga.TotalHarvestCredits != 8 {
		t.Errorf("账号甲状态不对：%+v", ga)
	}
	if gb.Name != "守护乙" || gb.State != "idle" || gb.Action != "depart" || gb.TotalHarvests != 0 {
		t.Errorf("账号乙状态不对：%+v", gb)
	}
	mu.Lock()
	if claimTokens["tok-ga"] != 1 || claimTokens["tok-gb"] != 0 {
		t.Errorf("只应给到站的账号甲收割，统计=%v", claimTokens)
	}
	if departTokens["tok-ga"] != 1 || departTokens["tok-gb"] != 1 {
		t.Errorf("两账号都应被派遣出发，统计=%v", departTokens)
	}
	mu.Unlock()
	noteMu.Lock()
	noteText := strings.Join(notes, "\n")
	noteMu.Unlock()
	if !strings.Contains(noteText, "「守护甲」猫咪旅行归来") || !strings.Contains(noteText, "「守护乙」检测到猫咪闲置") {
		t.Errorf("日志应标出对应账号名：%s", noteText)
	}
}

func TestTravelGuardian_MultiAccountsDailySweep(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/activity/growth/buddy/travel/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "OK",
				"data": map[string]any{
					"state": "traveling", "buddy_id": 1,
					"arrive_at":  time.Now().Unix() + 1800,
					"server_now": time.Now().Unix(),
				},
			})
		case "/v2/activity/growth/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{"tasks": []map[string]any{}},
			})
		case "/v2/billing/meter/compensation-status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{"active": false, "claimed": false, "credit_num": 0},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	var (
		noteMu sync.Mutex
		notes  []string
	)
	guardian := NewTravelGuardian(GuardianConfig{
		Endpoint: ts.URL,
		AccountsGetter: func() []GuardianAccount {
			return []GuardianAccount{
				{ID: "acc_ga", Name: "守护甲", Cred: credential.Credential{Token: "tok-ga", UID: "uid-ga"}},
				{ID: "acc_gb", Name: "守护乙", Cred: credential.Credential{Token: "tok-gb", UID: "uid-gb"}},
			}
		},
		OnNote: func(level, text string) {
			noteMu.Lock()
			notes = append(notes, text)
			noteMu.Unlock()
		},
		MinInterval:    10 * time.Millisecond,
		MaxInterval:    100 * time.Millisecond,
		AutoDailySweep: true,
	})

	guardian.checkOnce(context.Background())
	st := guardian.GetStatus()
	today := time.Now().Format("2006-01-02")
	if st.LastDailySweepDate != today {
		t.Errorf("全部账号都应标记今日已触发扫荡，得到 %q", st.LastDailySweepDate)
	}
	for _, a := range st.Accounts {
		if a.LastDailySweepDate != today {
			t.Errorf("账号 %s 应独立记录今日扫荡日期：%+v", a.ID, a)
		}
	}

	// 等待两个账号的异步每日扫荡完成，日志各带账号名。
	deadline := time.Now().Add(2 * time.Second)
	for {
		noteMu.Lock()
		joined := strings.Join(notes, "\n")
		noteMu.Unlock()
		if strings.Contains(joined, "「守护甲」") && strings.Contains(joined, "「守护乙」") && strings.Contains(joined, "每日守护") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("两个账号的每日守护扫荡日志未出现：%s", joined)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
