package webui

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/multicheckin"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 多账号每日签到 ----------
//
// 学习 WorkBuddy Helper 的多账号签到模式：账号池里的每个账号（国内版与国际版）
// 各自持有一份凭据，查询/领取按账号独立发起、并发执行；已签账号按幂等成功
// 处理，不再重复领。国际版自 2026-12-16 起也有每日签到活动，走同一对接口。

func multiAccountLabel(id, nickname, uid string) string {
	if nickname != "" {
		return nickname + " (" + uid + ")"
	}
	if uid != "" {
		return uid
	}
	return id
}

// handleCheckinAccounts 查询账号池全部账号的签到状态（只读）。
func (s *Server) handleCheckinAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	accounts := multicheckin.ListStatuses(s.probe(), s.checkinDeps())
	if accounts == nil {
		accounts = []multicheckin.AccountStatus{}
	}
	writeJSON(w, map[string]any{
		"accounts": accounts,
		"count":    len(accounts),
	})
}

// handleCheckinAccountsClaim 对指定账号（或显式 all=true 的全部账号）领取今日签到积分（幂等写操作）。
// 请求体必须为合法 JSON 对象：{"all":true} 或 {"accounts":[{"side":"cn"|"intl","id":"..."}]}。
func (s *Server) handleCheckinAccountsClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		All      bool               `json:"all"`
		Accounts []multicheckin.Ref `json:"accounts"`
	}
	if err := decodeMutationBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}
	if (req.All && len(req.Accounts) > 0) || (!req.All && len(req.Accounts) == 0) {
		writeErr(w, http.StatusBadRequest, "必须且只能指定 all=true 或非空 accounts 列表")
		return
	}

	refs := req.Accounts
	if !req.All {
		for _, ref := range refs {
			if (ref.Side != string(variant.CN) && ref.Side != string(variant.Intl)) || strings.TrimSpace(ref.ID) == "" {
				writeErr(w, http.StatusBadRequest, "账号参数无效：side 必须精确为 cn 或 intl，且 id 不能为空")
				return
			}
		}
	} else {
		refs = nil
		for _, side := range []variant.ID{variant.CN, variant.Intl} {
			accs, err := credential.ListAccounts(s.probe(), side)
			if err != nil {
				continue
			}
			for _, a := range accs {
				refs = append(refs, multicheckin.Ref{Side: string(side), ID: a.ID})
			}
		}
	}
	if len(refs) == 0 {
		writeJSON(w, map[string]any{
			"results": []multicheckin.ClaimOutcome{},
			"note":    "账号池里还没有账号",
		})
		return
	}

	outcomes := multicheckin.Claim(s.probe(), s.checkinDeps(), refs)
	if outcomes == nil {
		outcomes = []multicheckin.ClaimOutcome{}
	}
	claimed, already, skipped, failed, credit := 0, 0, 0, 0, 0
	for _, o := range outcomes {
		name := multiAccountLabel(o.ID, o.Nickname, o.UID)
		switch {
		case o.Error != "":
			failed++
			s.logf("签到（多账号）：%s 失败：%s", name, o.Error)
		case o.Skipped == "inactive":
			skipped++
		case o.AlreadyCheckedIn:
			already++
		default:
			claimed++
			credit += o.Credit
			s.logf("签到（多账号）：%s 领取成功，本次 %d 积分", name, o.Credit)
		}
	}
	note := fmt.Sprintf("多账号签到完成：成功领取 %d 个，已签过 %d 个", claimed, already)
	if skipped > 0 {
		note += fmt.Sprintf("，无活动/跳过 %d 个", skipped)
	}
	if failed > 0 {
		note += fmt.Sprintf("，失败 %d 个", failed)
	}
	if credit > 0 {
		note += fmt.Sprintf("，共得 %d 积分", credit)
	}
	writeJSON(w, map[string]any{
		"results": outcomes,
		"claimed": claimed,
		"already": already,
		"skipped": skipped,
		"failed":  failed,
		"credit":  credit,
		"note":    note,
	})
}

// handleCheckinAccountsAuto 对所有账号（国内版 + 国际版）执行自动签到：先查、今天未签才领。
func (s *Server) handleCheckinAccountsAuto(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	if !s.autoCheckinEnabled() {
		writeJSON(w, map[string]any{
			"skipped": "disabled",
			"note":    "自动签到已关闭（在「每日签到」页的「打开界面时自动签到」里可以打开）。",
			"results": []multicheckin.ClaimOutcome{},
		})
		return
	}
	outcomes := multicheckin.AutoClaimAll(s.probe(), s.checkinDeps())
	if outcomes == nil {
		outcomes = []multicheckin.ClaimOutcome{}
	}
	claimed, already, skipped, failed, credit := 0, 0, 0, 0, 0
	for _, o := range outcomes {
		name := multiAccountLabel(o.ID, o.Nickname, o.UID)
		switch {
		case o.Error != "":
			failed++
			s.logf("自动签到（多账号）：%s 失败：%s", name, o.Error)
		case o.Skipped == "inactive":
			skipped++
		case o.AlreadyCheckedIn:
			already++
		default:
			claimed++
			credit += o.Credit
			s.logf("自动签到（多账号）：%s 领取成功，本次 %d 积分", name, o.Credit)
		}
	}
	note := fmt.Sprintf("多账号自动签到：新领取 %d 个，已签过 %d 个", claimed, already)
	if skipped > 0 {
		note += fmt.Sprintf("，跳过 %d 个", skipped)
	}
	if failed > 0 {
		note += fmt.Sprintf("，失败 %d 个", failed)
	}
	if credit > 0 {
		note += fmt.Sprintf("，共得 %d 积分", credit)
	}
	writeJSON(w, map[string]any{
		"results": outcomes,
		"claimed": claimed,
		"already": already,
		"skipped": skipped,
		"failed":  failed,
		"credit":  credit,
		"note":    note,
	})
}
