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

	for _, state := range []string{"arrived", "idle", "traveling"} {
		currentState = state
		if got := guardian.checkOnce(context.Background()); got < cfg.MinInterval {
			t.Fatalf("wait %v", got)
		}
		if guardian.GetStatus().LastState != state {
			t.Fatalf("status not observed: %s", state)
		}
	}
	// arrived 自动收割+再派遣，idle 自动派遣，traveling 只等待。
	if statusCalls.Load() != 3 || claimCalls.Load() != 1 || departCalls.Load() != 2 {
		t.Fatalf("status=%d claim=%d depart=%d", statusCalls.Load(), claimCalls.Load(), departCalls.Load())
	}
	if st := guardian.GetStatus(); st.TotalHarvests != 1 || st.TotalHarvestCredits != 8 {
		t.Fatalf("收割统计不对: %+v", st)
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
	defer mu.Unlock()
	if claimTokens["tok-ga"] != 1 || len(claimTokens) != 1 || departTokens["tok-ga"] != 1 || departTokens["tok-gb"] != 1 {
		t.Errorf("收割/派遣应按账号各自凭据执行: claim=%v depart=%v", claimTokens, departTokens)
	}
}

func TestGuardianDailySweepMarksOnlyAfterSuccess(t *testing.T) {
	var failTasks atomic.Bool
	failTasks.Store(true)
	var taskCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/activity/growth/buddy/travel/status":
			_, _ = w.Write([]byte(`{"code":0,"data":{"state":"traveling","arrive_at":9999999999,"server_now":1}}`))
		case "/v2/activity/growth/tasks":
			taskCalls.Add(1)
			if failTasks.Load() {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"msg":"OK","data":{"tasks":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	g := NewTravelGuardian(GuardianConfig{Endpoint: ts.URL, AutoDailySweep: true, CredGetter: func() (credential.Credential, error) {
		return credential.Credential{Token: "fixture", UID: "test"}, nil
	}})
	today := time.Now().Format("2006-01-02")
	waitSweep := func(wantCalls int32) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			g.mu.RLock()
			inFlight := len(g.sweepInFlight)
			g.mu.RUnlock()
			if inFlight == 0 && taskCalls.Load() >= wantCalls {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("扫荡未在时限内结束: taskCalls=%d", taskCalls.Load())
	}

	// 第一轮扫荡失败：不落日期。
	g.checkOnce(context.Background())
	waitSweep(1)
	if st := g.GetStatus(); st.LastDailySweepDate != "" {
		t.Fatalf("扫荡失败不应标记今日已扫: %+v", st)
	}
	callsAfterFail := taskCalls.Load()

	// 下一轮自动重试，成功后才标记。
	failTasks.Store(false)
	g.checkOnce(context.Background())
	waitSweep(callsAfterFail + 1)
	deadline := time.Now().Add(3 * time.Second)
	for g.GetStatus().LastDailySweepDate != today && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := g.GetStatus(); st.LastDailySweepDate != today {
		t.Fatalf("扫荡成功后应标记今日: %+v", st)
	}

	// 已标记后不再重复扫荡。
	callsAfterSuccess := taskCalls.Load()
	g.checkOnce(context.Background())
	time.Sleep(100 * time.Millisecond)
	if taskCalls.Load() != callsAfterSuccess {
		t.Errorf("今日已扫荡不应重复执行: %d -> %d", callsAfterSuccess, taskCalls.Load())
	}
}

func TestTravelGuardian_ArrivedDepartFailureRecorded(t *testing.T) {
	var departCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/activity/growth/buddy/travel/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "OK",
				"data": map[string]any{
					"state": "arrived", "buddy_id": 1001,
					"arrive_at": time.Now().Unix(), "server_now": time.Now().Unix(),
				},
			})
		case "/activity/growth/buddy/travel/claim":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "OK",
				"data": map[string]any{"reward_credit": 8},
			})
		case "/activity/growth/buddy/travel/depart":
			departCalls.Add(1)
			http.Error(w, "upstream down", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	var noteLevels, noteTexts []string
	g := NewTravelGuardian(GuardianConfig{
		Endpoint: ts.URL,
		CredGetter: func() (credential.Credential, error) {
			return credential.Credential{Token: "tok", UID: "uid"}, nil
		},
		OnNote: func(level, text string) {
			noteLevels = append(noteLevels, level)
			noteTexts = append(noteTexts, text)
		},
		MinInterval: 10 * time.Millisecond,
		MaxInterval: 100 * time.Millisecond,
	})
	g.checkOnce(context.Background())

	st := g.GetStatus()
	if st.TotalHarvests != 1 || st.TotalHarvestCredits != 8 {
		t.Fatalf("收割成功应照常计入统计: %+v", st)
	}
	if departCalls.Load() != 1 {
		t.Fatalf("到站后应尝试再次派遣，得到 %d 次", departCalls.Load())
	}
	if st.LastError == "" || !strings.Contains(st.LastError, "再次派遣") {
		t.Errorf("再次派遣失败应写入 LastError: %q", st.LastError)
	}
	if len(st.Accounts) != 1 || st.Accounts[0].Action != "harvest" || !strings.Contains(st.Accounts[0].ActionDetail, "再次派遣失败") {
		t.Errorf("失败动作不应记为 harvest_and_depart 成功: %+v", st.Accounts)
	}
	for i, text := range noteTexts {
		if strings.Contains(text, "已再次启程") {
			t.Errorf("派遣失败时不应提示已启程: %s", text)
		}
		if noteLevels[i] == "bad" && strings.Contains(text, "再次派遣失败") {
			return
		}
	}
	t.Errorf("派遣失败应通过 OnNote(bad) 报错，得到 levels=%v texts=%v", noteLevels, noteTexts)
}
