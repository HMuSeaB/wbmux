package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/dataimport"
)

// startDataScheduler 在界面常驻期间跑数据导入定时任务。
//
// 只在 wbmux 进程活着时运行；任务本身幂等，重启后到点会再检查一次。
func (s *Server) startDataScheduler() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-s.done
		cancel()
	}()
	dataimport.RunScheduler(ctx, s.probe(), 30*time.Second, func(format string, args ...any) {
		s.logf("数据导入："+format, args...)
	})
}

// dataJobView 是回给界面的任务形态：附带解析后的数据库绝对路径。
type dataJobView struct {
	dataimport.Job
	ResolvedDB string `json:"resolvedDb"`
}

func toDataJobView(j dataimport.Job) dataJobView {
	db, _ := dataimport.ResolveDBPath(j)
	return dataJobView{Job: j, ResolvedDB: db}
}

type dataJobRequest struct {
	Source          string   `json:"source"`
	Sheet           string   `json:"sheet"`
	Name            string   `json:"name"`
	Table           string   `json:"table"`
	DBPath          string   `json:"dbPath"`
	KeyColumns      []string `json:"keyColumns"`
	IntervalMinutes int      `json:"intervalMinutes"`
	Enabled         *bool    `json:"enabled"`
}

// handleDataJobs 读取 / 新增数据导入任务。
//
//	GET  /api/data/jobs → 任务列表 + 默认 SQLite 路径
//	POST /api/data/jobs → 新增任务
func (s *Server) handleDataJobs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		st, err := dataimport.LoadJobs()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		dataimport.SortJobs(st.Jobs)
		views := make([]dataJobView, 0, len(st.Jobs))
		for _, j := range st.Jobs {
			views = append(views, toDataJobView(j))
		}
		defaultDB, _ := dataimport.DefaultDBPath()
		writeJSON(w, map[string]any{"jobs": views, "defaultDb": defaultDB})
	case http.MethodPost:
		var req dataJobRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体无法解析")
			return
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		var keys []string
		for _, k := range req.KeyColumns {
			for _, part := range strings.Split(k, ",") {
				if p := strings.TrimSpace(part); p != "" {
					keys = append(keys, p)
				}
			}
		}
		job, err := dataimport.AddJob(dataimport.Job{
			Name:            strings.TrimSpace(req.Name),
			Source:          strings.TrimSpace(req.Source),
			Sheet:           strings.TrimSpace(req.Sheet),
			Table:           strings.TrimSpace(req.Table),
			DBPath:          strings.TrimSpace(req.DBPath),
			KeyColumns:      keys,
			IntervalMinutes: req.IntervalMinutes,
			Enabled:         enabled,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, map[string]any{"job": toDataJobView(job)})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET / POST")
	}
}

type dataJobUpdateRequest struct {
	ID              string `json:"id"`
	Enabled         *bool  `json:"enabled"`
	IntervalMinutes *int   `json:"intervalMinutes"`
}

// handleDataJobUpdate 修改任务的启用状态或自动同步间隔。
func (s *Server) handleDataJobUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req dataJobUpdateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少任务 id")
		return
	}
	if _, ok, err := dataimport.FindJob(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	} else if !ok {
		writeErr(w, http.StatusNotFound, "找不到任务")
		return
	}
	if req.IntervalMinutes != nil && *req.IntervalMinutes < 0 {
		writeErr(w, http.StatusBadRequest, "同步间隔不能为负数")
		return
	}
	updated, err := dataimport.UpdateJob(id, func(j *dataimport.Job) error {
		if req.Enabled != nil {
			j.Enabled = *req.Enabled
		}
		if req.IntervalMinutes != nil {
			j.IntervalMinutes = *req.IntervalMinutes
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"job": toDataJobView(updated)})
}

type dataJobIDRequest struct {
	ID string `json:"id"`
}

// handleDataJobRemove 删除任务（不删除已导入的 SQLite 数据）。
func (s *Server) handleDataJobRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req dataJobIDRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少任务 id")
		return
	}
	_, ok, err := dataimport.RemoveJob(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "找不到任务")
		return
	}
	writeJSON(w, map[string]any{"ok": true, "id": id})
}

type dataSyncRequest struct {
	ID  string `json:"id"`
	All bool   `json:"all"`
}

// handleDataSync 立即同步一个或全部任务。
//
// 同步结果里的业务失败（如源表主键列消失）放在 errors 数组里以 200 返回，
// 让界面能同时展示其他成功的任务；只有请求本身不合法才用 4xx。
func (s *Server) handleDataSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req dataSyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	if !req.All && strings.TrimSpace(req.ID) == "" {
		writeErr(w, http.StatusBadRequest, "缺少任务 id（同步全部请用 all=true）")
		return
	}

	var jobs []dataimport.Job
	if req.All {
		st, err := dataimport.LoadJobs()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		dataimport.SortJobs(st.Jobs)
		jobs = st.Jobs
	} else {
		j, ok, err := dataimport.FindJob(strings.TrimSpace(req.ID))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if !ok {
			writeErr(w, http.StatusNotFound, "找不到任务")
			return
		}
		jobs = []dataimport.Job{j}
	}

	// 同一时间只跑一批同步：手动连点/定时器与界面同时触发时，
	// 第二次直接告知"正在进行"，不让它们排队重复扫同一个大文件。
	if !s.dataSyncMu.TryLock() {
		writeErr(w, http.StatusConflict, "已有同步任务正在进行，请稍候")
		return
	}
	defer s.dataSyncMu.Unlock()

	results := make([]dataimport.SyncResult, 0, len(jobs))
	errs := make([]string, 0)
	probe := s.probe()
	for _, j := range jobs {
		res, err := dataimport.SyncJob(probe, j)
		if err != nil {
			errs = append(errs, "任务「"+j.Name+"」失败："+err.Error())
			s.logf("数据导入任务「%s」失败：%v", j.Name, err)
			continue
		}
		results = append(results, res)
		s.logf("数据导入任务「%s」完成：读取 %d 行，新增 %d，跳过 %d", j.Name, res.Seen, res.Inserted, res.Skipped)
	}
	writeJSON(w, map[string]any{"results": results, "errors": errs})
}
