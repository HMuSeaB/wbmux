// 存储清理的界面接口。
//
// # 三个入口，分工固定
//
//	GET  /api/storage/audit    只读盘点：每类占多少、按当前判据可回收多少
//	POST /api/storage/prune    清理：先算计划，confirm 后才动文件（进回收站）
//	POST /api/storage/exclude  备份排除规则：追加 / 撤销构建产物规则
//
// # 为什么 prune 也要两道确认
//
// 与 /api/sessions/clean 同一套约定：dryRun=false **且** confirm=true 才执行。
// 清理的虽是"缓存"，但备份是改前副本、日志是排障证据，一个布尔值太容易被
// 顺手传上来。body 里两个字段都写着，调用方就得明确表达"我要删"。
//
// # 为什么删除走回收站
//
// 复用 internal/sessions 的 SHFileOperationW 实现（sessions.MoveToTrash），
// 不自己写第二份 syscall：两份实现必然会漂。
package webui

import (
	"encoding/json"
	"net/http"
	"os"
	"sort"

	"github.com/HMuSeaB/wbmux/internal/sessions"
	"github.com/HMuSeaB/wbmux/internal/storage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// storageRoot 返回客户端数据目录。用 probe 解析而不是写死 ~/.workbuddy，
// 因为两套档位（国内/国际）目录不同，macOS 也不是这个路径。
func (s *Server) storageRoot() string {
	if s.dataDirFn != nil {
		return s.dataDirFn()
	}
	return s.probe().DataDir(variant.CN)
}

// storageOptions 从查询参数解析判据，缺省值交给 storage.Options.Fill。
func storageOptions(days, emptyDays int, artifacts, all bool) storage.Options {
	return storage.Options{
		Days:             days,
		EmptySessionDays: emptyDays,
		BuildArtifacts:   artifacts,
		All:              all,
	}.Fill()
}

// handleStorageAudit 只读盘点。扫描 2.8 万文件约 1–2 秒，
// 所以界面必须"打开页面才扫"，不能挂进 5 秒轮询。
func (s *Server) handleStorageAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	q := r.URL.Query()
	opts := storageOptions(intParam(q.Get("days"), 14), intParam(q.Get("emptyDays"), 7),
		q.Get("artifacts") == "1", q.Get("all") == "1")

	rep, err := storage.Scan(s.storageRoot(), opts)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "盘点失败："+err.Error())
		return
	}
	writeJSON(w, rep)
}

// pruneRequest 是清理请求体。
type pruneRequest struct {
	DryRun         bool     `json:"dryRun"`
	Confirm        bool     `json:"confirm"`
	Kinds          []string `json:"kinds"`
	Days           int      `json:"days"`
	EmptyDays      int      `json:"emptyDays"`
	BuildArtifacts bool     `json:"buildArtifacts"`
	// All 为真时忽略年龄：整个类别都清（"全部"范围）。
	All bool `json:"all"`
	// Permanent 为真时直接物理删除（不进回收站），删了无法恢复。
	// 默认仍是移入回收站；只有前端明确勾选并二次确认才会传 true。
	Permanent bool `json:"permanent"`
	// SessionID 非空时只清这一个会话的备份（排行榜上的"清这条"）。
	SessionID string `json:"sessionId"`
	// SessionIDs 是项目级清理：一次清一组会话的备份。
	SessionIDs []string `json:"sessionIds"`
}

// handleStoragePrune 预演或执行清理。GET 等价于全类别预演，方便直接打开看。
func (s *Server) handleStoragePrune(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET 或 POST")
		return
	}

	req := pruneRequest{}
	if r.Method == http.MethodPost {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON："+err.Error())
			return
		}
	} else {
		q := r.URL.Query()
		req.Days = intParam(q.Get("days"), 14)
		req.EmptyDays = intParam(q.Get("emptyDays"), 7)
		req.BuildArtifacts = q.Get("artifacts") == "1"
		for _, k := range q["kind"] {
			req.Kinds = append(req.Kinds, k)
		}
	}

	opts := storageOptions(req.Days, req.EmptyDays, req.BuildArtifacts, req.All)

	var plan storage.Plan
	var err error
	if len(req.SessionIDs) > 0 {
		plan, err = storage.PlanSessionsPrune(s.storageRoot(), req.SessionIDs, opts)
	} else if req.SessionID != "" {
		// 单会话清理：范围收到一个目录，避免"清这条"顺手带走别人的备份。
		plan, err = storage.PlanSessionPrune(s.storageRoot(), req.SessionID, opts)
	} else {
		kinds := make([]storage.Kind, 0, len(req.Kinds))
		for _, k := range req.Kinds {
			kinds = append(kinds, storage.Kind(k))
		}
		plan, err = storage.PlanPrune(s.storageRoot(), kinds, opts)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// 预演：只回计划。前端拿它渲染"将清理 N 个文件 / M MB"。
	mode := "trash"
	if req.Permanent {
		mode = "permanent"
	}
	if req.DryRun || !req.Confirm {
		writeJSON(w, map[string]any{
			"executed": false,
			"mode":     mode,
			"plan":     plan,
		})
		return
	}

	// 用批处理：备份动辄上万个小文件，逐条移回收站在本机要十几分钟。
	// 批内失败会自动退化为逐条重试，所以 failed 仍然是单条可信的。
	var res storage.Result
	if req.Permanent {
		// 永久删除：逐条 os.Remove（批量回调里连续删，失败按文件回退定位），
		// 目录项走 RemoveAll。不进回收站，所以必须在界面上二次确认。
		res = storage.ExecuteBatched(plan, removeFilesPermanent, storage.RemoveAll, 200)
	} else {
		res = storage.ExecuteBatched(plan, sessions.MoveToTrashMany, sessions.MoveToTrash, 200)
	}
	writeJSON(w, map[string]any{
		"executed": true,
		"mode":     mode,
		"plan":     plan,
		"result":   res,
	})
}

// removeFilesPermanent 批量永久删除文件（不进回收站）。
// 单个失败不中断，返回第一个错误让 ExecuteBatched 退化为逐条重试定位。
func removeFilesPermanent(paths []string) error {
	var firstErr error
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// excludeRequest 是排除规则的变更请求。Action 只有 add / remove 两值。
type excludeRequest struct {
	Action string `json:"action"` // "add"（默认）或 "remove"
	// Confirm 与 prune 不同：这里不改文件内容，改的是"以后要不要备份"，
	// 所以只要求一个 confirm，够表达"我知道在改客户端配置"。
	Confirm    bool `json:"confirm"`
	ActiveDays int  `json:"activeDays"`
}

// handleStorageExclude 追加或撤销构建产物排除规则。
func (s *Server) handleStorageExclude(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req excludeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON："+err.Error())
		return
	}
	if !req.Confirm {
		// 没确认就把将要动的规则与影响面回过去，前端据此弹确认框。
		writeJSON(w, map[string]any{
			"executed": false,
			"patterns": storage.BuildExcludes,
			"action":   orDefault(req.Action, "add"),
		})
		return
	}

	var res storage.Exclusion
	switch orDefault(req.Action, "add") {
	case "add":
		// 先记"要保持"，再补齐：顺序反过来的话，客户端恰好在两步之间重写
		// 清单，补齐就白做了，而标记已经写上，看起来像成功。
		_ = storage.SetExclusionsEnabled(s.storageRoot(), true)
		res = storage.AddBuildExcludes(s.storageRoot(), req.ActiveDays)
	case "remove":
		// 先关守护再撤规则：否则 90 秒后守护进程会把刚撤掉的补回来。
		_ = storage.SetExclusionsEnabled(s.storageRoot(), false)
		res = storage.RemoveBuildExcludes(s.storageRoot(), req.ActiveDays)
	default:
		writeErr(w, http.StatusBadRequest, "未知的 action："+req.Action)
		return
	}
	writeJSON(w, map[string]any{"executed": true, "result": res})
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// sandboxPruneRequest 是沙箱审计日志的清理请求体。
//
// 与 pruneRequest 分开：这里的执行是**永久删除**（默认），所以 Trash 必须
// 显式给 true 才走回收站。审计日志进回收站会在 C 盘再占一份同样体积，
// 用户实测回收站因此涨到 8GB——默认值必须选"不占第二份"的那边。
type sandboxPruneRequest struct {
	DryRun     bool `json:"dryRun"`
	Confirm    bool `json:"confirm"`
	RetainDays int  `json:"retainDays"`
	Trash      bool `json:"trash"`
}

// handleStorageSandbox 盘点沙箱审计日志（按天目录）。
//
// 只读，且不缓存：一天几百个文件，比整库扫描便宜得多，界面切进来就能算。
func (s *Server) handleStorageSandbox(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	retain := intParam(r.URL.Query().Get("retainDays"), storage.SandboxRetentionDays)
	writeJSON(w, storage.ScanSandbox(s.storageRoot(), retain))
}

// handleStorageSandboxPrune 预演或执行沙箱日志清理。
//
// 今天那一天永远不进计划（storage.ScanSandbox 里就排除了），所以这里不需要
// 再做一次日期判断；需要防的是"用户以为清理会进回收站"——返回里带 mode 字段
// 明确告诉前端这次是 permanent 还是 trash。
func (s *Server) handleStorageSandboxPrune(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET 或 POST")
		return
	}

	req := sandboxPruneRequest{RetainDays: storage.SandboxRetentionDays}
	if r.Method == http.MethodPost {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON："+err.Error())
			return
		}
	} else {
		req.DryRun = true
	}
	if req.RetainDays <= 0 {
		req.RetainDays = storage.SandboxRetentionDays
	}

	plan, err := storage.PlanSandboxPrune(s.storageRoot(), req.RetainDays)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "计算清理计划失败："+err.Error())
		return
	}
	mode := "permanent"
	if req.Trash {
		mode = "trash"
	}

	if req.DryRun || !req.Confirm {
		writeJSON(w, map[string]any{
			"executed": false,
			"mode":     mode,
			"plan":     plan,
		})
		return
	}

	var res storage.Result
	if req.Trash {
		// 目录项走逐条：SHFileOperation 对目录与文件的处理方式不同。
		res = storage.Execute(plan, sessions.MoveToTrash)
	} else {
		res = storage.Execute(plan, storage.RemoveAll)
	}
	writeJSON(w, map[string]any{
		"executed": true,
		"mode":     mode,
		"plan":     plan,
		"result":   res,
	})
}

// sessionMeta 合并两个来源的会话标识：客户端库（权威）与对话文件（兜底）。
//
// 库里删掉记录的会话原本只显示 ID —— 一排十六进制，用户无法判断该清哪条
// （2026-12-04 反馈）。对话正文仍在 projects/<slug>/<id>.jsonl，里面有
// ai-title 与项目 slug，所以缺什么就从那里补什么。
//
// 库优先：它的标题是用户/客户端确认过的；文件里的 ai-title 只是兜底。
func (s *Server) sessionMeta(root string, ids []string) map[string]storage.TranscriptHint {
	out := make(map[string]storage.TranscriptHint, len(ids))
	meta := map[string]sessions.Session{}
	scanMu.Lock()
	idx, err := sessions.Scan(s.probe(), sessions.Options{KeepDays: 365, KeepPerProject: 50})
	scanMu.Unlock()
	if err == nil && idx != nil {
		for _, sess := range idx.Sessions {
			meta[sess.ID] = sess
		}
	}

	var missing []string
	for _, id := range ids {
		if m, ok := meta[id]; ok {
			out[id] = storage.TranscriptHint{Title: m.Title, Project: m.ProjectRaw}
			continue
		}
		missing = append(missing, id)
	}

	hints := storage.TranscriptHints(root, missing)
	for _, id := range missing {
		out[id] = hints[id]
	}
	return out
}

// handleStorageSessions 按会话给出占用排行。
//
// 分类总量能回答"清哪一类"，回答不了"清谁的"——而真实场景里往往是一个在跑
// 构建的会话独占大半（2026-12-02 实测单会话 2.1GB）。所以这里把 sessions
// 的标题/项目/正文大小与 workspace/sessions 下的备份占用拼到一起。
//
// 标题来自 sessions.Scan，与「会话中心」同源；扫不出来（库被锁、记录已删）
// 就退回空标题，界面显示会话 ID 前 8 位，不让整张表因此变空。
func (s *Server) handleStorageSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	q := r.URL.Query()
	opts := storageOptions(intParam(q.Get("days"), 14), intParam(q.Get("emptyDays"), 7),
		q.Get("artifacts") == "1", q.Get("all") == "1")

	root := s.storageRoot()
	usage := storage.Sessions(root, opts)

	ids := make([]string, 0, len(usage))
	for _, u := range usage {
		ids = append(ids, u.ID)
	}
	meta := s.sessionMeta(root, ids)
	for i := range usage {
		if m, ok := meta[usage[i].ID]; ok {
			usage[i].Title = m.Title
			usage[i].Project = m.Project
		}
	}

	limit := intParam(q.Get("limit"), 20)
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	if len(usage) > limit {
		usage = usage[:limit]
	}
	writeJSON(w, map[string]any{"sessions": usage})
}

// handleStorageOthers 返回"不清理但占地方"的目录占用。
//
// 单独一个入口而不是塞进 audit：blog/blobs/binaries 里常有几十万个小文件，
// 算它们比算分类总量慢，不该让主表格跟着一起等。界面先出分类表，再补这一块。
func (s *Server) handleStorageOthers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	writeJSON(w, map[string]any{"others": storage.Others(s.storageRoot())})
}

// handleStorageProjects 按项目聚合占用。
//
// 会话排行回答"哪一条"，但用户真正会动手的对象往往是"哪个仓库"——一个
// SlateTerm 项目下挂着十几条会话，逐条清很烦。这里按项目路径归组，
// 归一化键用 sessions.Session.Project（跨来源已统一盘符/斜杠），
// 展示用原样路径 ProjectRaw。
func (s *Server) handleStorageProjects(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	q := r.URL.Query()
	opts := storageOptions(intParam(q.Get("days"), 14), intParam(q.Get("emptyDays"), 7),
		q.Get("artifacts") == "1", q.Get("all") == "1")

	usage := storage.Sessions(s.storageRoot(), opts)
	ids := make([]string, 0, len(usage))
	for _, u := range usage {
		ids = append(ids, u.ID)
	}
	meta := s.sessionMeta(s.storageRoot(), ids)

	type agg struct {
		Key         string `json:"key"`
		Project     string `json:"project"`
		Sessions    int    `json:"sessions"`
		Backup      int64  `json:"backupBytes"`
		Meta        int64  `json:"metaBytes"`
		Other       int64  `json:"otherBytes"`
		Bytes       int64  `json:"bytes"`
		Reclaimable int64  `json:"reclaimableBytes"`
		// IDs 是该项目的会话 ID，界面"清这个项目"要用它下发 sessionIds。
		IDs []string `json:"ids"`
	}
	groups := map[string]*agg{}
	for _, u := range usage {
		// 没有元数据的会话（记录已删、库被锁）统一归到一个桶里。
		// 早先按 "unknown:<id>" 分组，结果二十行"（未知项目）"各占一行，
		// 表看着像坏了，用户也读不出信息。
		key, label := "unknown", "（未记录项目）"
		if m, ok := meta[u.ID]; ok && m.Project != "" {
			key = m.Project
			label = m.Project
		}

		g := groups[key]
		if g == nil {
			g = &agg{Key: key, Project: label}
			groups[key] = g
		}
		g.Sessions++
		g.Backup += u.Backup
		g.Meta += u.Meta
		g.Other += u.Other
		g.Bytes += u.Bytes
		g.Reclaimable += u.Reclaimable
		g.IDs = append(g.IDs, u.ID)
	}

	out := make([]*agg, 0, len(groups))
	for _, g := range groups {
		out = append(out, g)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	if len(out) > 20 {
		out = out[:20]
	}
	writeJSON(w, map[string]any{"projects": out})
}
