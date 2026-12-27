package growth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/credential"
)

// TestManualTaskFlags 只能手动完成的任务不能被标成可自动化。
func TestManualTaskFlags(t *testing.T) {
	for _, code := range []string{"donate_author", "wb_finder_follow"} {
		if !IsManualTask(code) {
			t.Errorf("%s 应标记为需手动完成", code)
		}
		if (rawTask{TaskCode: code}).toGrowthTask().CanAutomate {
			t.Errorf("%s 的 can_automate 应为 false", code)
		}
	}
	if IsManualTask("Buddy_APP_Click") {
		t.Error("Buddy_APP_Click 不应标记为手动任务")
	}
	if !(rawTask{TaskCode: "Buddy_APP_Click"}).toGrowthTask().CanAutomate {
		t.Error("Buddy_APP_Click 的 can_automate 应为 true")
	}
}

// TestBuddyAppSequence513Payload 5.13.2 载荷必须与客户端真实调用点一致：
// discover 无业务字段、enter_click 的 isFirstPage 为布尔值、同意事件带 buddyId。
func TestBuddyAppSequence513Payload(t *testing.T) {
	evs := BuildBuddyAppSequence513("cb_test", "测试应用")
	if len(evs) != 5 {
		t.Fatalf("应构造 5 个事件，实际 %d", len(evs))
	}
	if len(evs[0]) != 1 || evs[0]["eventCode"] != "buddyapp_discover_click" {
		t.Errorf("discover_click 载荷不对: %v", evs[0])
	}
	enter := evs[2]
	if enter["eventCode"] != "buddyapp_enter_click" {
		t.Errorf("第 3 个事件应为 enter_click: %v", enter)
	}
	if v, ok := enter["isFirstPage"].(bool); !ok || !v {
		t.Errorf("isFirstPage 应为布尔 true，实际 %T %v", enter["isFirstPage"], enter["isFirstPage"])
	}
	if _, has := enter["mode"]; has {
		t.Errorf("5.13.2 载荷不应带 mode: %v", enter)
	}
	auth := evs[3]
	if auth["buddyId"] != "cb_test" || auth["elementId"] != "cb_test" {
		t.Errorf("auth_confirm_click 应带 buddyId/elementId: %v", auth)
	}
}

// TestSweepAllListsManualPending 只有手动任务待办时，战报应如实列出"需手动完成"而不是空详情。
func TestSweepAllListsManualPending(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/activity/growth/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{"tasks": []map[string]any{
					{
						"task_code": "wb_finder_follow", "title": "关注公众号与视频号",
						"description":   "登录小程序并关注官方公众号与视频号满 24 小时",
						"reward_credit": 50, "reward_energy": 5, "accept_status": "not_accepted",
					},
					{
						"task_code": "first_buddy", "title": "领取一只 Buddy",
						"reward_credit": 300, "reward_energy": 8,
						"target": 1, "current": 1, "accept_status": "claimed",
					},
				}},
			})
		case "/v2/billing/meter/compensation-status":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"active": false}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	client := NewClient(ts.URL)
	res, err := client.SweepAll(credential.Credential{Token: "test-token", UID: "uid-manual"})
	if err != nil {
		t.Fatalf("SweepAll: %v", err)
	}
	if res.TasksCompleted != 0 {
		t.Fatalf("应 0 项完成，实际 completed=%d", res.TasksCompleted)
	}
	found := false
	for _, d := range res.Details {
		if d.TaskCode == "wb_finder_follow" && d.Skipped && strings.Contains(d.Message, "需手动完成") {
			found = true
		}
	}
	if !found {
		t.Fatalf("战报应列出手动任务详情，实际 %+v", res.Details)
	}
}
