package webui

import (
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 所有账号额度 ----------
//
// 「额度与计费」页原本只展示两侧当前主账号的实时额度（usage.LiveAccounts）。
// 账号池里的其他账号（国内备用号、国际版账号）也要能一眼看到各自的积分包
// 余量与可用模型数，所以这里为每个账号调用带缓存的 accountLive（复用
// 账号模型页同一份 5 分钟缓存，不额外增加上游压力）。

type accountQuotaView struct {
	Side            string              `json:"side"`
	ID              string              `json:"id"`
	UID             string              `json:"uid"`
	Nickname        string              `json:"nickname"`
	Active          bool                `json:"active"`
	IsMain          bool                `json:"isMain"`
	HasRefreshToken bool                `json:"hasRefreshToken"`
	ExpiresAt       int64               `json:"expiresAt,omitempty"`
	OK              bool                `json:"ok"`
	Err             string              `json:"err,omitempty"`
	Note            string              `json:"note,omitempty"`
	ModelCount      int                 `json:"modelCount"`
	FreeModelCount  int                 `json:"freeModelCount"`
	Packages        []usage.LivePackage `json:"packages,omitempty"`
	// Cards 是赠送包/免费包的逐张明细（含每张真实到期时刻），来自官方
	// get-user-resource-free-packages；界面按到期时间分组展示。
	Cards    []usage.FreeCard `json:"cards,omitempty"`
	CardsErr string           `json:"cardsErr,omitempty"`
	Remain   float64          `json:"remain"`
	Total    float64          `json:"total"`
}

// handleAccountsQuota 返回账号池里全部账号（国内 + 国际，含主账号）的实时额度。
// GET /api/accounts/quota?refresh=1 强制刷新（否则复用 5 分钟缓存）。
func (s *Server) handleAccountsQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	force := r.URL.Query().Get("refresh") == "1"
	p := s.probe()

	type quotaJob struct {
		side variant.ID
		acc  credential.Account
	}
	var jobs []quotaJob
	for _, side := range []variant.ID{variant.CN, variant.Intl} {
		accounts, err := credential.ListAccounts(p, side)
		if err != nil {
			continue
		}
		for _, acc := range accounts {
			jobs = append(jobs, quotaJob{side: side, acc: acc})
		}
	}

	views := make([]accountQuotaView, len(jobs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, j quotaJob) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			acc := j.acc
			v := accountQuotaView{
				Side:            string(j.side),
				ID:              acc.ID,
				UID:             acc.UID,
				Nickname:        acc.Nickname,
				Active:          acc.Active,
				IsMain:          acc.Active,
				HasRefreshToken: strings.TrimSpace(acc.RefreshToken) != "",
				ExpiresAt:       acc.ExpiresAt,
			}
			live, err := s.accountLive(j.side, acc, force)
			if err != nil {
				v.Err = err.Error()
				views[i] = v
				return
			}
			if live != nil {
				v.OK = live.OK
				v.Err = live.Err
				if live.Nickname != "" {
					v.Nickname = live.Nickname
				}
				if live.UID != "" {
					v.UID = live.UID
				}
				v.Packages = live.Packages
				for _, pkg := range live.Packages {
					v.Remain += pkg.Remain
					v.Total += pkg.Total
				}
				// 汇总包只有估算的 30 天窗口；赠送包的真实逐张到期时间要按
				// 自己的凭据查明细接口（和面板同一数据源）。
				var codes []string
				seenCode := map[string]bool{}
				for _, pkg := range live.Packages {
					if pkg.Kind == "bonus" && pkg.Code != "" && !seenCode[pkg.Code] {
						seenCode[pkg.Code] = true
						codes = append(codes, pkg.Code)
					}
				}
				if len(codes) > 0 {
					cards, cerr := s.accountFreeCards(j.side, acc, codes, force)
					if cerr != nil {
						v.CardsErr = cerr.Error()
					} else {
						v.Cards = cards
						// 主账号的卡明细刚强制重拉过：直接写回面板的卡缓存（同一
						// 主账号凭据、同一个上游接口），面板下一轮轮询直接命中，
						// 不再为同一份数据重拉一次 77KB 的明细接口。
						if force && v.IsMain && len(cards) > 0 {
							uid := acc.UID
							if live.UID != "" {
								uid = live.UID
							}
							storeFreeCards(string(j.side), uid, codes, cards)
						}
					}
				}
				v.ModelCount = len(live.Models)
				for _, m := range live.Models {
					if m.FreeNow {
						v.FreeModelCount++
					}
				}
				// 主账号也是 embed 面板额度段的数据源（LiveAccountsCached 快照）。
				// 强制刷新拿到新鲜数据后写回同一份快照，面板下一轮 5 秒轮询就
				// 和这里对齐，不再一边 3,113.44/3,798、一边 684/3,798。
				if force && v.IsMain && !live.Stale && live.Err == "" {
					// UID 为空时补账号池里的 UID：写回快照与上面写回卡缓存
					// 用同一个 UID，面板按 UID 分键才能命中同一份缓存。
					if live.UID == "" {
						live.UID = acc.UID
					}
					s.storeLiveAccount(j.side, live)
				}
			}
			views[i] = v
		}(i, j)
	}
	wg.Wait()

	// 国内在前、国际在后；同侧主账号排最前。
	sideOrder := map[string]int{"cn": 0, "intl": 1}
	sort.SliceStable(views, func(a, b int) bool {
		sa, sb := sideOrder[views[a].Side], sideOrder[views[b].Side]
		if sa != sb {
			return sa < sb
		}
		if views[a].IsMain != views[b].IsMain {
			return views[a].IsMain
		}
		return false
	})

	writeJSON(w, map[string]any{
		"accounts": views,
		"count":    len(views),
		"note":     "每个账号使用自己的凭据实时拉取积分包与模型清单（5 分钟缓存）。",
	})
}

// storeLiveAccount 把强制刷新得到的主账号实时数据写回 usage 的共享快照，
// 让 embed 面板（只读快照）与主面板显示同一份数据。测试可替换。
func (s *Server) storeLiveAccount(id variant.ID, acc *usage.LiveAccount) {
	if s.storeLiveAccountFn != nil {
		s.storeLiveAccountFn(id, acc)
		return
	}
	usage.StoreLiveAccount(id, acc)
}

// accountCardsTTL 是逐张赠送卡到期明细的缓存时长。//
// 与账号实时数据同为 5 分钟：免费卡每天才发，不会秒变；额度页刷新按钮
// （refresh=1）会绕过缓存强制重拉。
const accountCardsTTL = 5 * time.Minute

type accountCardsEntry struct {
	at    time.Time
	codes string
	cards []usage.FreeCard
}

// accountFreeCards 取某账号的逐张赠送卡明细，带 5 分钟缓存；刷新失败但
// 有旧缓存时沿用旧值，避免额度页因为一次网络抖动把到期时间全抹掉。
func (s *Server) accountFreeCards(side variant.ID, acc credential.Account, codes []string, force bool) ([]usage.FreeCard, error) {
	key := string(side) + ":" + acc.ID
	codeKey := strings.Join(codes, ",")

	s.accountCardsMu.Lock()
	if e, ok := s.accountCardsCache[key]; ok && e.codes == codeKey && !force &&
		time.Since(e.at) < accountCardsTTL {
		cp := append([]usage.FreeCard(nil), e.cards...)
		s.accountCardsMu.Unlock()
		return cp, nil
	}
	s.accountCardsMu.Unlock()

	fn := s.freeCardsForAccountFn
	if fn == nil {
		fn = usage.FreeCardsForAccount
	}
	cards, err := fn(side, acc, codes)
	if err != nil {
		s.accountCardsMu.Lock()
		if e, ok := s.accountCardsCache[key]; ok && e.codes == codeKey {
			cp := append([]usage.FreeCard(nil), e.cards...)
			s.accountCardsMu.Unlock()
			return cp, nil
		}
		s.accountCardsMu.Unlock()
		return nil, err
	}

	s.accountCardsMu.Lock()
	if s.accountCardsCache == nil {
		s.accountCardsCache = map[string]accountCardsEntry{}
	}
	s.accountCardsCache[key] = accountCardsEntry{
		at:    time.Now(),
		codes: codeKey,
		cards: append([]usage.FreeCard(nil), cards...),
	}
	s.accountCardsMu.Unlock()
	return cards, nil
}
