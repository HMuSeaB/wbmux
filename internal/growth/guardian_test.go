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
	if statusCalls.Load() != 3 || claimCalls.Load() != 0 || departCalls.Load() != 0 || guardian.GetStatus().TotalHarvests != 0 {
		t.Fatalf("status=%d claim=%d depart=%d", statusCalls.Load(), claimCalls.Load(), departCalls.Load())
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
	if st.TotalHarvests != 0 || st.TotalHarvestCredits != 0 {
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
	if ga.Name != "守护甲" || ga.State != "arrived" || ga.Action != "" || ga.TotalHarvests != 0 || ga.TotalHarvestCredits != 0 {
		t.Errorf("账号甲状态不对：%+v", ga)
	}
	if gb.Name != "守护乙" || gb.State != "idle" || gb.Action != "" || gb.TotalHarvests != 0 {
		t.Errorf("账号乙状态不对：%+v", gb)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(claimTokens) != 0 || len(departTokens) != 0 {
		t.Fatal("background reward mutation")
	}
}

func TestGuardianDoesNotSweepEvenWithLegacySetting(t *testing.T) {
	var bad atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/activity/growth/buddy/travel/status" {
			bad.Add(1)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"state":"arrived"}}`))
	}))
	defer ts.Close()
	g := NewTravelGuardian(GuardianConfig{Endpoint: ts.URL, AutoDailySweep: true, CredGetter: func() (credential.Credential, error) {
		return credential.Credential{Token: "fixture", UID: "test"}, nil
	}})
	g.checkOnce(context.Background())
	g.checkOnce(context.Background())
	st := g.GetStatus()
	if st.LastDailySweepDate != "" || st.TotalHarvests != 0 || bad.Load() != 0 {
		t.Fatalf("unexpected scheduled work: %+v / %d", st, bad.Load())
	}
}
