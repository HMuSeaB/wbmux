package autoupdate

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 5.13+ 的 Windows 客户端改成了「版本化安装布局」：
//
//	<安装根>\versions\<版本>\WorkBuddy-app.exe   真正在跑的版本目录
//	<安装根>\versions\.<版本>.stub\             待下次重启替换的受信二进制
//	<安装根>\activation.record                 激活记录（pending / healthy / recovery）
//
// 更新器（update-service.win32.js）会自动检查并把新版 ZIP 解包到
// `<安装根>\versions\<新版本>`，再写 `activation.record=pending`。
// 只锁下载缓存目录还不够：已经解包出来的更高版本目录留在 versions 下，
// 客户端一调 checkForUpdates 就会发现 `version-already-published` 并直接进入
// ready 状态（2026-12-26 实测日志：`Versioned update already published on disk
// (5.14.1); treating as staged` → `State changed: ready`）。
//
// 所以开启「禁止客户端自动更新」时，必须把比当前运行版本更高的版本目录、
// 对应 `.stub` 以及指向它的 pending 激活记录一并隔离（移动到同盘的隔离目录，
// 不删除，可原样搬回）。

// activationRecordMagic 是 5.13+ 版本化安装激活记录（activation.record）的魔数。
const activationRecordMagic = "WB-ACTIVATION-1"

// HealthyActivationRecord 生成规范的 healthy 激活记录，与客户端
// ActivationRecordCodec.serialize 的输出逐字节一致：
//
//	WB-ACTIVATION-1
//	<revision>
//	healthy
//	<active>
//	-
//	0
//
// revision 必须为正整数，非法时按 1 处理。
func HealthyActivationRecord(currentVersion string, revision int) string {
	if revision < 1 {
		revision = 1
	}
	return fmt.Sprintf("%s\n%d\nhealthy\n%s\n-\n0\n", activationRecordMagic, revision, currentVersion)
}

// readActivationRecordRevision 读取现有 activation.record 的 revision（第 2 行），
// 文件缺失或无法解析时返回 0。
func readActivationRecordRevision(recordPath string) int {
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		return 0
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) < 2 || lines[0] != activationRecordMagic {
		return 0
	}
	rev, err := strconv.Atoi(strings.TrimSpace(lines[1]))
	if err != nil || rev < 1 {
		return 0
	}
	return rev
}

// EnsureHealthyActivationRecord 确保 <installRoot>\activation.record 存在、可解析且是
// 指向 currentVersion 的 healthy 记录。已是该状态时不动并返回 (false, nil)。
//
// 为什么隔离 pending 记录后必须补一份：5.13+ 的 launcher（根目录 WorkBuddy.exe）
// 在通知点击 / 协议唤起时先读 activation.record，记录缺失会直接弹
// "应用无法安全启动，安装可能已损坏"（2026-12-27 实测：隔离 pending 记录后，
// 点任务完成通知即触发）。原记录能读出 revision 时沿用，避免凭空回退。
func EnsureHealthyActivationRecord(installRoot, currentVersion string) (bool, error) {
	if strings.TrimSpace(installRoot) == "" || strings.TrimSpace(currentVersion) == "" {
		return false, nil
	}
	recordPath := filepath.Join(installRoot, "activation.record")
	rev := readActivationRecordRevision(recordPath)
	if rev > 0 {
		if raw, err := os.ReadFile(recordPath); err == nil {
			lines := strings.Split(string(raw), "\n")
			if len(lines) >= 4 && lines[2] == "healthy" && lines[3] == currentVersion {
				return false, nil
			}
		}
	} else {
		rev = 1
	}
	if err := os.WriteFile(recordPath, []byte(HealthyActivationRecord(currentVersion, rev)), 0o644); err != nil {
		return false, fmt.Errorf("写入 healthy 激活记录失败: %w", err)
	}
	return true, nil
}

// VersionedLayout 描述一处版本化安装的定位信息。
type VersionedLayout struct {
	// InstallRoot 是安装根目录（versions 的父目录）。
	InstallRoot string
	// CurrentVersion 是当前正在使用的版本号（如 "5.13.2"）。
	CurrentVersion string
}

// NewerVersionedResidues 返回 versions 下比 currentVersion 更高的版本目录与
// 对应的 `.stub` 目录（绝对路径，稳定排序：先版本目录，再 stub）。
//
// currentVersion 非法或 installRoot 下没有 versions 目录时返回空。
func NewerVersionedResidues(installRoot, currentVersion string) []string {
	if installRoot == "" || strings.TrimSpace(currentVersion) == "" {
		return nil
	}
	versionsDir := filepath.Join(installRoot, "versions")
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".stub") {
			v := strings.TrimSuffix(strings.TrimPrefix(name, "."), ".stub")
			if compareDottedVersion(v, currentVersion) > 0 {
				dirs = append(dirs, filepath.Join(versionsDir, name))
			}
			continue
		}
		if compareDottedVersion(name, currentVersion) > 0 {
			dirs = append(dirs, filepath.Join(versionsDir, name))
		}
	}
	// ReadDir 已按文件名排序；这里保持确定顺序即可。
	return dirs
}

// QuarantineNewerVersioned 把比 currentVersion 更高的版本残留隔离到 destRoot。
//
// 返回被移动的源路径与第一个错误。隔离措施：
//   - `versions\<ver>` 与 `versions\.<ver>.stub` 整体移动到 destRoot（同盘 rename；
//     跨盘退回递归复制后删除源）；
//   - 若 `activation.record` 处于 pending 且指向被隔离的版本，把它改名为
//     `activation.record.wbmux-quarantined`（原文件留同目录备份，不再被 launcher 读取），
//     避免启动器继续拉起已经不存在的版本。
//
// 正在使用的 currentVersion 目录不会被碰；destRoot 为空时不执行。
func QuarantineNewerVersioned(installRoot, currentVersion, destRoot string) ([]string, error) {
	if strings.TrimSpace(destRoot) == "" {
		return nil, fmt.Errorf("隔离目录为空")
	}
	residues := NewerVersionedResidues(installRoot, currentVersion)
	if len(residues) == 0 {
		return nil, nil
	}
	if err := os.MkdirAll(destRoot, 0o755); err != nil {
		return nil, fmt.Errorf("创建隔离目录失败: %w", err)
	}

	var moved []string
	var firstErr error
	quarantinedVersions := make([]string, 0, len(residues))
	for _, src := range residues {
		dst := filepath.Join(destRoot, filepath.Base(src))
		if err := movePath(src, dst); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("隔离 %s 失败: %w", src, err)
			}
			continue
		}
		moved = append(moved, src)
		base := filepath.Base(src)
		if strings.HasPrefix(base, ".") && strings.HasSuffix(base, ".stub") {
			quarantinedVersions = append(quarantinedVersions, strings.TrimSuffix(strings.TrimPrefix(base, "."), ".stub"))
		} else {
			quarantinedVersions = append(quarantinedVersions, base)
		}
	}

	if len(quarantinedVersions) > 0 {
		rec := filepath.Join(installRoot, "activation.record")
		rev := readActivationRecordRevision(rec)
		if quarantinePendingRecord(rec, destRoot, quarantinedVersions) {
			moved = append(moved, rec)
			// 停用 pending 记录后必须补一份指向当前版本的 healthy 记录，
			// 否则 launcher 读不到记录，点通知/协议唤起会弹"应用无法安全启动"。
			if rev < 1 {
				rev = 1
			}
			if werr := os.WriteFile(rec, []byte(HealthyActivationRecord(currentVersion, rev)), 0o644); werr != nil && firstErr == nil {
				firstErr = fmt.Errorf("写入 healthy 激活记录失败: %w", werr)
			}
		}
	}
	return moved, firstErr
}

// quarantinePendingRecord 检查 activation.record：状态为 pending 且提到了被隔离的版本时，
// 备份到 destRoot 后原位改名停用。返回是否动了文件。
func quarantinePendingRecord(recordPath, destRoot string, versions []string) bool {
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		return false
	}
	text := string(raw)
	if !strings.Contains(text, "pending") {
		return false
	}
	hit := false
	for _, v := range versions {
		if strings.Contains(text, v) {
			hit = true
			break
		}
	}
	if !hit {
		return false
	}
	_ = os.WriteFile(filepath.Join(destRoot, "activation.record.orig"), raw, 0o644)
	newPath := recordPath + ".wbmux-quarantined"
	if err := os.Rename(recordPath, newPath); err != nil {
		return false
	}
	return true
}

// TimestampedQuarantineDir 返回 <installRoot>\.wbmux-quarantine\<时间戳>。
// 与安装目录同盘，rename 立即完成，且 VersionsGC 只扫 versions 子目录，不会误扫到这里。
func TimestampedQuarantineDir(installRoot string, now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	return filepath.Join(installRoot, ".wbmux-quarantine", now.Format("20060102-150405"))
}

// movePath 先尝试 rename；跨盘（EXDEV/同类错误）时退回递归复制后删除源。
func movePath(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("目标已存在: %s", dst)
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyTree(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	if err := os.RemoveAll(src); err != nil {
		return fmt.Errorf("源已复制到 %s，但清理源失败: %w", dst, err)
	}
	return nil
}

// copyTree 递归复制文件或目录（保留权限；不跟随符号链接）。
func copyTree(src, dst string) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return copyFile(src, dst, fi.Mode())
	}
	if err := os.MkdirAll(dst, fi.Mode().Perm()|0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		s := filepath.Join(src, e.Name())
		d := filepath.Join(dst, e.Name())
		info, err := os.Lstat(s)
		if err != nil {
			return err
		}
		if info.IsDir() {
			if err := copyTree(s, d); err != nil {
				return err
			}
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue // 不复制符号链接
		}
		if err := copyFile(s, d, info.Mode()); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode.Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// compareDottedVersion 比较 "5.13.2" 这类点分数字版本；任一段不是数字时返回 0（视为不可比）。
// 只用于筛选"比当前更高"的版本目录，宁可漏判也不当成可隔离对象。
func compareDottedVersion(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(strings.TrimSpace(a), "v"), ".")
	pb := strings.Split(strings.TrimPrefix(strings.TrimSpace(b), "v"), ".")
	if len(pa) < 2 || len(pb) < 2 {
		return 0
	}
	for _, seg := range pa {
		if _, err := strconv.Atoi(seg); err != nil {
			return 0
		}
	}
	for _, seg := range pb {
		if _, err := strconv.Atoi(seg); err != nil {
			return 0
		}
	}
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		x, y := 0, 0
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x > y {
			return 1
		}
		if x < y {
			return -1
		}
	}
	return 0
}
