// 安装包解包与版本对比的界面接口。
//
// # 为什么面板要做这件事
//
// 客户端的更新说明是 SPA 页面，静态抓不到；用户真正想问的是「这次更新改了什么」，
// 而唯一可信的答案在安装包自己的文件表里。asar 头部给每个文件带 size 与 SHA256，
// 所以「读两个头部 + 逐文件比对」就能在面板里秒回，不需要先解开二十万个文件。
//
// # 边界
//
//   - 解包依赖 7-Zip（NSIS 是 7z 压缩块）。没装就明确报错，不当成「解开了但没内容」。
//   - 解出来的东西放在 settings 目录的 generated/unpack/ 下，属于缓存，可随时删。
//   - 只读客户端安装目录，不写它一个字节。
package webui

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/HMuSeaB/wbmux/internal/asarx"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// updateTarget 是「已装的那份」。
type updateTarget struct {
	Version     string   `json:"version"`
	InstallDir  string   `json:"installDir"`
	Asar        string   `json:"asar"`
	Files       int      `json:"files"`
	Bytes       int64    `json:"bytes"`
	VersionDirs []string `json:"versionDirs"`
	// Error 非空表示找到了安装但读不了 asar（例如权限、或打包格式变了）。
	Error string `json:"error,omitempty"`
}

// installedApp 定位已装客户端的版本、目录与 app.asar。
// 先国内后国际：两套共存时国内是主用，和面板其它地方一致。
func (s *Server) installedApp() updateTarget {
	probe := s.probe()
	for _, id := range []variant.ID{variant.CN, variant.Intl} {
		inst := probe.Detect(id, "")
		if !inst.Found || inst.ResourcesDir == "" {
			continue
		}
		t := updateTarget{InstallDir: inst.InstallDir, Asar: filepath.Join(inst.ResourcesDir, "app.asar")}
		if b, err := os.ReadFile(filepath.Join(inst.InstallDir, "version")); err == nil {
			t.Version = strings.TrimSpace(string(b))
		}
		if entries, err := asarx.Parse(t.Asar); err == nil {
			sum := asarx.Summarize(entries)
			t.Files, t.Bytes, t.VersionDirs = sum.Files, sum.Bytes, sum.VersionDirs
		} else {
			t.Error = err.Error()
		}
		return t
	}
	return updateTarget{Error: "没找到已安装的客户端"}
}

// updateCandidate 是「可以拿来对比的那份」：安装包或现成的 app.asar。
type updateCandidate struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Kind string `json:"kind"` // "installer" | "asar"
}

// handleUpdateInspect 只读：已装版本 + 某个目录下的候选包。
//
// 让面板自己扫目录而不是弹文件选择框：这是本地工具，路径输入框比
// 浏览器文件接口更直接，也不会把 450 MB 的包整个读进内存。
func (s *Server) handleUpdateInspect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, "Downloads")
		}
	}

	installed := s.installedApp()

	var candidates []updateCandidate
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			lower := strings.ToLower(name)
			kind := ""
			switch {
			case strings.HasSuffix(lower, ".asar"):
				kind = "asar"
			case strings.HasSuffix(lower, ".exe") && strings.Contains(lower, "workbuddy"):
				kind = "installer"
			}
			if kind == "" {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			candidates = append(candidates, updateCandidate{
				Path: filepath.Join(dir, name), Name: name, Size: info.Size(), Kind: kind,
			})
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Size > candidates[j].Size })

	writeJSON(w, map[string]any{
		"ok":         true,
		"dir":        dir,
		"installed":  installed,
		"candidates": candidates,
		"sevenZip":   asarx.Find7z() != "",
	})
}

type updateDiffRequest struct {
	OldAsar string `json:"oldAsar"`
	NewAsar string `json:"newAsar"`
	Top     int    `json:"top"`
}

// handleUpdateDiff 对比两份 app.asar。只读，秒回。
func (s *Server) handleUpdateDiff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req updateDiffRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON："+err.Error())
		return
	}
	oldPath, newPath := strings.TrimSpace(req.OldAsar), strings.TrimSpace(req.NewAsar)
	if oldPath == "" {
		oldPath = s.installedApp().Asar
	}
	if newPath == "" {
		writeErr(w, http.StatusBadRequest, "缺少 newAsar")
		return
	}
	if _, err := os.Stat(newPath); err != nil {
		writeErr(w, http.StatusBadRequest, "新 asar 读不到："+err.Error())
		return
	}

	oldEntries, err := asarx.Parse(oldPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读旧 asar 失败："+err.Error())
		return
	}
	newEntries, err := asarx.Parse(newPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读新 asar 失败："+err.Error())
		return
	}
	diff := asarx.Compare(oldEntries, newEntries)
	// 前端只拿 TOP N，但「新增 3691 个」本身就是结论，所以计数单独给。
	counts := map[string]int{
		"addedCount":   len(diff.Added),
		"removedCount": len(diff.Removed),
		"changedCount": len(diff.Changed),
	}

	// 面板不需要两万个新增文件——TOP N + 完整计数就够判断「这次改了什么」。
	top := req.Top
	if top <= 0 || top > 50 {
		top = 15
	}
	if len(diff.Added) > top {
		diff.Added = diff.Added[:top]
	}
	if len(diff.Removed) > top {
		diff.Removed = diff.Removed[:top]
	}
	if len(diff.Changed) > top {
		diff.Changed = diff.Changed[:top]
	}
	writeJSON(w, map[string]any{"ok": true, "diff": diff, "counts": counts})
}

type updateUnpackRequest struct {
	Path   string `json:"path"`
	Asar   string `json:"asar"`
	DryRun bool   `json:"dryRun"`
}

// handleUpdateUnpack 解安装包，返回里面的 app.asar（以及直接对比的建议）。
//
// 解包目录固定在 <settings>/generated/unpack/<包名>/：属于缓存，面板上可以
// 明说「删了不影响客户端」，避免用户以为这是安装动作。
func (s *Server) handleUpdateUnpack(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req updateUnpackRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON："+err.Error())
		return
	}
	exe := strings.TrimSpace(req.Path)
	st, err := os.Stat(exe)
	if err != nil || st.IsDir() {
		writeErr(w, http.StatusBadRequest, "安装包路径无效")
		return
	}
	if strings.EqualFold(filepath.Ext(exe), ".asar") {
		writeJSON(w, map[string]any{"ok": true, "asar": exe, "warnings": []string{}, "note": "已经是 app.asar，可直接对比"})
		return
	}

	cacheDir, err := config.CacheDir()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "取缓存目录失败："+err.Error())
		return
	}
	outDir := filepath.Join(cacheDir, "unpack", strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe)))
	if req.DryRun {
		writeJSON(w, map[string]any{"ok": true, "dryRun": true, "outDir": outDir, "sevenZip": asarx.Find7z() != ""})
		return
	}

	asars, warnings, err := asarx.UnpackInstaller(exe, outDir)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok":       true,
		"outDir":   outDir,
		"asar":     asars[0],
		"asars":    asars,
		"warnings": warnings,
	})
}
