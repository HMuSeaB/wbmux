package webui

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/multicheckin"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 多账号每日签到 ----------
//
// 学习 WorkBuddy Helper 的多账号签到模式：账号池里的每个国内版账号各自持有一份
// 凭据，查询/领取按账号独立发起、并发执行；已签账号按幂等成功处理，不再重复领。
// 国际版没有每日签到活动，只列出账号并注明。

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

// handleCheckinAccountsClaim 对指定账号（或全部账号）领取今日签到积分（幂等写操作）。
// 请求体：{all:true} 或 {accounts:[{side,id}]}；为空时等价 all。
func (s *Server) handleCheckinAccountsClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		All      bool               `json:"all"`
		Accounts []multicheckin.Ref `json:"accounts"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "请求体无法解析")
			return
		}
	}

	refs := req.Accounts
	if req.All || len(refs) == 0 {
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

// handleCheckinAccountsAuto 对所有国内账号执行自动签到：先查、今天未签才领。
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
