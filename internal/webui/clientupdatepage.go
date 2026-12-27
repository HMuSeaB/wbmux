package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/autoupdate"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 禁止客户端自动更新（开关与路径自适应） ----------
//
// 与 internal/update（wbmux 自己怎么升级）是两件不同的事：
//   - 这里管的是客户端（WorkBuddy）的启动静默更新；
//   - internal/update 管的是 wbmux 自己的二进制在线升级。
//
// 原理见 internal/autoupdate：客户端 `early-silent-startup-update` 读的是
// `<数据目录>/app/app-config.json` 的 userSetting，那是优先级最高的一层。

// ClientUpdateTarget 描述检测到的一个客户端 app-config.json 目标。
type ClientUpdateTarget struct {
	Side    string `json:"side"`    // "cn" | "intl" | "custom"
	Label   string `json:"label"`   // 显示名，如 "国内版数据目录" / "自定义指定路径"
	DataDir string `json:"dataDir"` // 数据根目录
	Path    string `json:"path"`    // app-config.json 物理绝对路径
	Dir     string `json:"dir"`     // 所在文件夹绝对路径（供打开目录用）
	Exists  bool   `json:"exists"`  // 该文件是否已实际存在
	Status  string `json:"status"`  // "disabled"(已关闭自动更新/受保护) | "official"(官方默认) | "missing"(尚未创建)
}

// ClientUpdateResult 记录策略应用后的汇总状态。
type ClientUpdateResult struct {
	Enabled        bool                 `json:"enabled"`
	CustomPath     string               `json:"customPath"`
	Targets        []ClientUpdateTarget `json:"targets"`
	ModifiedCount  int                  `json:"modifiedCount"`
	ProtectedCount int                  `json:"protectedCount"`
	DownloadLocked bool                 `json:"downloadLocked"`
	LockedPaths    []string             `json:"lockedPaths,omitempty"`
	// Residue 是 versions/ 下仍然存在、比当前运行版本更高的版本残留。
	// 5.13+ 的版本化更新器一旦有这些目录就会直接进入 ready 状态（提示"新版本已就绪"）。
	Residue []string `json:"residue,omitempty"`
	// Quarantined 是本次开启策略时实际隔离（移动到 <安装根>\.wbmux-quarantine\）的残留路径。
	Quarantined []string `json:"quarantined,omitempty"`
	Note        string   `json:"note"`
}

// handleClientUpdatePolicy 读/写"禁止客户端自动更新"开关与自定义路径。
func (s *Server) handleClientUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			Enabled    *bool   `json:"enabled"`              // 可选，允许仅更新路径
			CustomPath *string `json:"customPath,omitempty"` // 可选，更新自定义路径
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体无法解析")
			return
		}

		cfg, err := config.Load()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		on := config.DisableAutoUpdateOn(cfg)
		if req.Enabled != nil {
			on = *req.Enabled
		}

		customPath := cfg.CustomClientAppConfigPath
		if req.CustomPath != nil {
			customPath = strings.TrimSpace(*req.CustomPath)
		}

		if err := s.updateConfig(func(c *config.Config) error {
			if req.Enabled != nil {
				c.DisableAutoUpdate = &on
			}
			if req.CustomPath != nil {
				c.CustomClientAppConfigPath = customPath
			}
			return nil
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "保存配置失败："+err.Error())
			return
		}

		result := s.applyClientUpdatePolicy(on, customPath)
		s.logf("客户端自动更新策略：已%s（目标: %d 处，改动: %d 处）", map[bool]string{true: "开启禁止", false: "恢复官方默认"}[on], len(result.Targets), result.ModifiedCount)
		writeJSON(w, result)
		return
	}

	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET 或 POST")
		return
	}

	cfg, err := config.Load()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	on := config.DisableAutoUpdateOn(cfg)
	targets := s.resolveClientUpdateTargets(cfg.CustomClientAppConfigPath)
	note := ""
	if len(targets) > 0 {
		var paths []string
		for _, t := range targets {
			paths = append(paths, t.Path)
		}
		if on {
			note = fmt.Sprintf("已防护 %d 处客户端配置（启动静默更新已关闭）：%s", len(targets), strings.Join(paths, "，"))
		} else {
			note = fmt.Sprintf("已检测到 %d 处客户端，当前保持官方默认更新策略：%s", len(targets), strings.Join(paths, "，"))
		}
	} else {
		note = "未检测到本地客户端数据目录。若您安装在非默认盘或使用了便携目录，可在下方指定自定义路径。"
	}

	result := ClientUpdateResult{
		Enabled:        on,
		CustomPath:     cfg.CustomClientAppConfigPath,
		Targets:        targets,
		DownloadLocked: autoupdate.IsDownloadLocked(),
		LockedPaths:    autoupdate.DefaultUpdatePaths(),
		Residue:        s.versionedResidues(),
		Note:           note,
	}
	if on && len(result.Residue) > 0 {
		result.Note = fmt.Sprintf("仍有 %d 处已下载的新版本残留未隔离（重启客户端会提示“新版本已就绪”）：%s——重新开启一次开关即可清理。",
			len(result.Residue), strings.Join(result.Residue, "，"))
	}
	writeJSON(w, result)
}

// resolveClientUpdateTargets 搜集并解析所有需要管理的 app-config.json 物理目标。
func (s *Server) resolveClientUpdateTargets(customPath string) []ClientUpdateTarget {
	var targets []ClientUpdateTarget
	seen := make(map[string]bool)

	addTarget := func(side, label, dataDir, targetFile string) {
		clean := filepath.Clean(targetFile)
		lower := strings.ToLower(clean)
		if seen[lower] {
			return
		}
		seen[lower] = true

		exists := false
		status := "missing"
		if raw, err := os.ReadFile(clean); err == nil {
			exists = true
			var doc map[string]json.RawMessage
			if json.Unmarshal(raw, &doc) == nil {
				if v, ok := doc[autoupdate.Key]; ok {
					var cur bool
					if json.Unmarshal(v, &cur) == nil && !cur {
						status = "disabled"
					} else {
						status = "official"
					}
				} else {
					status = "official"
				}
			} else {
				status = "official"
			}
		}

		targets = append(targets, ClientUpdateTarget{
			Side:    side,
			Label:   label,
			DataDir: dataDir,
			Path:    clean,
			Dir:     filepath.Dir(clean),
			Exists:  exists,
			Status:  status,
		})
	}

	// 1. 自定义路径优先（如果传入或配置了）
	customPath = strings.TrimSpace(customPath)
	if customPath != "" {
		absPath, err := filepath.Abs(customPath)
		if err == nil {
			fi, statErr := os.Stat(absPath)
			if statErr == nil && !fi.IsDir() {
				// 用户直接选定了具体 json 文件
				addTarget("custom", "自定义指定配置", filepath.Dir(absPath), absPath)
			} else {
				// 用户给的是目录
				pApp := filepath.Join(absPath, "app", "app-config.json")
				pRoot := filepath.Join(absPath, "app-config.json")
				if _, err := os.Stat(pApp); err == nil {
					addTarget("custom", "自定义数据目录", absPath, pApp)
				} else if _, err := os.Stat(pRoot); err == nil {
					addTarget("custom", "自定义配置目录", absPath, pRoot)
				} else {
					addTarget("custom", "自定义数据目录", absPath, pApp)
				}
			}
		}
	}

	// 2. 自动探测国内版与国际版
	sides := []struct {
		id    variant.ID
		side  string
		label string
	}{
		{variant.CN, "cn", "国内版数据目录"},
		{variant.Intl, "intl", "国际版数据目录"},
	}

	for _, item := range sides {
		dataDir := s.probe().DataDir(item.id)
		if dataDir == "" {
			continue
		}
		appConfigPath := filepath.Join(dataDir, "app", "app-config.json")
		if _, err := os.Stat(dataDir); err == nil {
			addTarget(item.side, item.label, dataDir, appConfigPath)
		} else if _, err := os.Stat(appConfigPath); err == nil {
			addTarget(item.side, item.label, dataDir, appConfigPath)
		}
	}

	// 3. 兜底策略：若宿主安装定位到了数据目录
	if len(targets) == 0 {
		for _, id := range []variant.ID{variant.CN, variant.Intl} {
			inst := s.probe().Detect(id, "")
			if inst.Found && inst.DataDir != "" {
				appConfigPath := filepath.Join(inst.DataDir, "app", "app-config.json")
				addTarget(string(id), string(id)+"宿主探测目录", inst.DataDir, appConfigPath)
			}
		}
	}

	return targets
}

// applyClientUpdatePolicy 应用策略到所有目标客户端配置。
func (s *Server) applyClientUpdatePolicy(on bool, customPath string) ClientUpdateResult {
	targets := s.resolveClientUpdateTargets(customPath)
	res := ClientUpdateResult{
		Enabled:    on,
		CustomPath: customPath,
		Targets:    targets,
	}
	var firstErr error

	if on {
		locked, lockErr := autoupdate.LockDownloadPaths()
		if lockErr != nil {
			firstErr = lockErr
		}
		res.DownloadLocked = len(locked) > 0
		res.LockedPaths = locked
		s.note(ProxyLogEntry{
			Level: "info",
			Text:  "已启用客户端防强制更新物理锁（含 5.13+ 版本化缓存目录：已清除残留安装包并锁死临时目录，杜绝后台静默下载）",
		})

		// 5.13+ 版本化布局：versions/ 下已解包的新版本目录会让客户端直接进入 ready
		// （提示“新版本已就绪 V5.14.1”），必须一并隔离。
		quarantined, qErr := s.quarantineNewerVersions()
		res.Quarantined = quarantined
		if qErr != nil && firstErr == nil {
			firstErr = qErr
		}
		if len(quarantined) > 0 {
			s.note(ProxyLogEntry{
				Level: "info",
				Text:  fmt.Sprintf("已隔离 %d 项已下载的新版本残留（移至安装目录 .wbmux-quarantine，可回退）：%s", len(quarantined), strings.Join(quarantined, "，")),
			})
		}
		// 隔离后确保版本化安装有一份指向当前版本的 healthy activation.record：
		// 缺失时 launcher 在通知点击 / 协议唤起时会报"应用无法安全启动"。
		for _, l := range s.versionedLayouts() {
			if _, herr := autoupdate.EnsureHealthyActivationRecord(l.InstallRoot, l.CurrentVersion); herr != nil && firstErr == nil {
				firstErr = herr
			}
		}
	} else {
		unlocked, _ := autoupdate.UnlockDownloadPaths()
		res.DownloadLocked = false
		res.LockedPaths = nil
		s.note(ProxyLogEntry{
			Level: "info",
			Text:  fmt.Sprintf("已解除客户端防更新物理锁并恢复官方自动更新通道（已恢复 %d 处更新目录读写权限）", len(unlocked)),
		})
	}

	if len(targets) == 0 {
		if on {
			res.Note = "未检测到本地客户端数据目录（已部署下载目录物理锁）。若您安装在非默认盘或使用了便携目录，可在下方指定自定义路径。"
		} else {
			res.Note = "未检测到本地客户端数据目录（已解除下载目录物理锁），已恢复官方原生更新策略。"
		}
		return res
	}

	for i, t := range targets {
		if on {
			_ = os.MkdirAll(filepath.Dir(t.Path), 0o755)
			changed, err := autoupdate.Ensure(t.Path)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if changed {
				res.ModifiedCount++
			}
			res.ProtectedCount++
			targets[i].Exists = true
			targets[i].Status = "disabled"
		} else {
			if _, err := os.Stat(t.Path); err != nil {
				// 文件原本就不存在，不需要动
				continue
			}
			changed, err := autoupdate.Release(t.Path)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if changed {
				res.ModifiedCount++
			}
			targets[i].Status = "official"
		}
	}
	res.Targets = targets

	if firstErr != nil {
		res.Note = "部分客户端配置写入失败: " + firstErr.Error()
		return res
	}

	var paths []string
	for _, t := range targets {
		paths = append(paths, t.Path)
	}
	pathSummary := strings.Join(paths, "，")

	if on {
		switch {
		case res.ModifiedCount > 0:
			res.Note = fmt.Sprintf("已成功开启保护并写入 %d 处客户端配置（已压制启动静默更新并锁死下载目录）：%s", res.ModifiedCount, pathSummary)
		case len(res.Quarantined) > 0:
			res.Note = fmt.Sprintf("已隔离 %d 项新版本残留并锁死更新缓存与下载目录（重启客户端后不再提示新版本就绪）：%s", len(res.Quarantined), pathSummary)
		default:
			res.Note = fmt.Sprintf("配置已生效，已防护 %d 处客户端（启动静默更新与后台下载已全面锁死）：%s", len(targets), pathSummary)
		}
	} else {
		if res.ModifiedCount > 0 {
			res.Note = fmt.Sprintf("已成功恢复 %d 处客户端官方原生更新策略与下载权限：%s", res.ModifiedCount, pathSummary)
		} else {
			res.Note = fmt.Sprintf("已恢复客户端官方原生更新策略与下载权限：%s", pathSummary)
		}
	}

	return res
}

// versionedLayouts 找出版本化安装布局（5.13+）的安装根与当前运行版本。
//
// 优先用用户钉住的宿主程序（设置里的 hostExe）；hostExe 为空（新用户默认状态）
// 或指向根目录启动器时，回退到 variant.Resolve 解析出 versions\<版本>\WorkBuddy-app.exe。
// Detect 会优先读 activation.record 的 healthy 版本，不会选到滞留的更高版本。
func (s *Server) versionedLayouts() []autoupdate.VersionedLayout {
	cfg, err := config.Load()
	hostVariant := ""
	if err == nil {
		hostVariant = cfg.HostVariant
	}
	exe := strings.TrimSpace(s.opts.HostExe)
	if _, inst, rerr := variant.Resolve(s.probe(), hostVariant, exe); rerr == nil && inst.Found && inst.Executable != "" {
		exe = inst.Executable
	}
	if exe == "" {
		return nil
	}
	verDir := filepath.Dir(filepath.Clean(exe))
	versionsDir := filepath.Dir(verDir)
	if !strings.EqualFold(filepath.Base(versionsDir), "versions") {
		return nil
	}
	ver := filepath.Base(verDir)
	if ver == "" || ver == "." || strings.HasPrefix(ver, ".") {
		return nil
	}
	root := filepath.Dir(versionsDir)
	return []autoupdate.VersionedLayout{{InstallRoot: root, CurrentVersion: ver}}
}

// versionedResidues 列出所有版本化安装里比当前版本更高、仍在磁盘上的版本残留。
func (s *Server) versionedResidues() []string {
	var all []string
	for _, l := range s.versionedLayouts() {
		all = append(all, autoupdate.NewerVersionedResidues(l.InstallRoot, l.CurrentVersion)...)
	}
	return all
}

// quarantineNewerVersions 把已下载的更高版本目录/占位记录隔离到安装根下的
// `.wbmux-quarantine\<时间戳>`（同盘移动，可回退），返回被移动的路径。
func (s *Server) quarantineNewerVersions() ([]string, error) {
	var moved []string
	var firstErr error
	now := time.Now()
	for _, l := range s.versionedLayouts() {
		dest := autoupdate.TimestampedQuarantineDir(l.InstallRoot, now)
		m, err := autoupdate.QuarantineNewerVersioned(l.InstallRoot, l.CurrentVersion, dest)
		if len(m) > 0 {
			moved = append(moved, m...)
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return moved, firstErr
}
