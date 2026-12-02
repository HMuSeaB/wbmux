// 排除规则的守护：客户端每次会话启动都会用内置默认值重写
// excluded_backup_roots.json，我们追加的规则被整份抹掉。实测（2026-12-02）
// 重启客户端后 projects/workspace 两条就没了，而这两条正是"别再备份自己的
// 备份与对话正文"的关键。
//
// 所以这里起一个低频巡检：每 90 秒看一次活跃会话的清单，缺了就补。
// 为什么是 90 秒而不是更短：这是"事后补"，不是实时一致——备份是消息级动作，
// 补一次之后短时间内不会再丢；扫描成本（读几十个小 JSON）也不值得更密。
//
// 用户点过「撤销」就不补：靠 storage.ExclusionsEnabled 的标记文件记住选择，
// 否则撤销会在 90 秒后被顶回来，那比不做还糟。
package webui

import (
	"context"
	"time"

	"github.com/HMuSeaB/wbmux/internal/storage"
)

const exclusionGuardInterval = 90 * time.Second

// startExclusionGuard 启动排除规则守护。与其它守护器一样，随 s.done 退出。
func (s *Server) startExclusionGuard() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-s.done
		cancel()
	}()
	go func() {
		// 先跑一次：客户端可能刚启动并抹掉过规则。
		s.runExclusionGuardOnce()
		tk := time.NewTicker(exclusionGuardInterval)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				s.runExclusionGuardOnce()
			}
		}
	}()
}

func (s *Server) runExclusionGuardOnce() {
	root := s.storageRoot()
	if root == "" || !storage.ExclusionsEnabled(root) {
		return
	}
	// 只在确实补上了东西时写日志，避免每 90 秒刷一行
	before := storage.MissingExclusions(root, 30)
	if before == 0 {
		return
	}
	storage.EnsureExclusions(root, 30)
	if after := storage.MissingExclusions(root, 30); after < before {
		s.logf("存储清理：客户端覆写了排除清单，已补回 %d 个会话的构建产物/自留目录规则", before-after)
	}
}
