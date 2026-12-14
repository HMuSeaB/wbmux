// Package asarx 读 Electron 的 app.asar 文件表，并对两个版本做逐文件对比。
//
// # 为什么不用外部工具
//
// asar 头部就是一段 JSON：每个文件带 size、offset 与 SHA256（unpacked 的除外）。
// 这意味着「这次更新改了什么」不需要把二十万个文件解出来，读两个头就够——
// 面板上点一下要秒回，不能让人等一分钟磁盘 IO。
//
// # 安装包
//
// 桌面版是 electron-builder 的 NSIS：外层 NSIS 里再套一层 app-64.7z，必须
// 解两次。这里只做「找 7z + 解 + 找 app.asar」，不自己实现解压。
package asarx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Entry 是 asar 里的一个文件。Unpacked 为真表示实体在 app.asar.unpacked/ 下，
// 不在这份归档里——Diff 仍然比较它（size/sha 来自头部），只是没法 Extract。
type Entry struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256,omitempty"`
	Unpacked bool   `json:"unpacked,omitempty"`
	Offset   int64  `json:"-"`
}

// MaxHeaderBytes 挡住畸形/非 asar 文件：真实头部 3–20 MB，给到 64 MB 足够。
const MaxHeaderBytes = 64 << 20

type asarNode struct {
	Files map[string]*asarNode `json:"files"`
	Size  int64                `json:"size"`
	// Integrity 只在文件节点上出现。
	Integrity *struct {
		Hash string `json:"hash"`
	} `json:"integrity"`
	Unpacked bool   `json:"unpacked"`
	Offset   string `json:"offset"`
}

// Parse 读 asar 头部并展开成 Entry 列表。
func Parse(asarPath string) ([]Entry, error) {
	f, err := os.Open(asarPath)
	if err != nil {
		return nil, fmt.Errorf("打开 asar 失败: %w", err)
	}
	defer f.Close()

	head := make([]byte, 16)
	if _, err := io.ReadFull(f, head); err != nil {
		return nil, fmt.Errorf("读取 asar 头部失败: %w", err)
	}
	jsonLen := int64(uint32(head[12]) | uint32(head[13])<<8 | uint32(head[14])<<16 | uint32(head[15])<<24)
	if jsonLen <= 0 || jsonLen > MaxHeaderBytes {
		return nil, fmt.Errorf("不是合法 asar（头部长度 %d）", jsonLen)
	}
	buf := make([]byte, jsonLen)
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, fmt.Errorf("读取 asar 头部 JSON 失败: %w", err)
	}
	var root asarNode
	if err := json.Unmarshal(buf, &root); err != nil {
		return nil, fmt.Errorf("解析 asar 头部 JSON 失败: %w", err)
	}

	var out []Entry
	// offset 是相对数据区起点的偏移；数据区起点 = 16+jsonLen 之后按 4 字节对齐。
	// 实测偏移恒为 +3（16+jsonLen 不是 4 的倍数时），不对齐会切出错误字节。
	dataStart := (int64(16) + jsonLen + 3) &^ 3
	var walk func(node *asarNode, prefix string)
	walk = func(node *asarNode, prefix string) {
		for name, child := range node.Files {
			if child == nil {
				continue
			}
			full := prefix + "/" + name
			if len(child.Files) > 0 {
				walk(child, full)
				continue
			}
			e := Entry{
				Path:     strings.TrimPrefix(full, "/"),
				Size:     child.Size,
				Unpacked: child.Unpacked,
			}
			if child.Integrity != nil {
				e.SHA256 = child.Integrity.Hash
			}
			// asar 头部里 offset 是字符串，别当数字用
			if off, err := strconv.ParseInt(strings.TrimSpace(child.Offset), 10, 64); err == nil {
				e.Offset = dataStart + off
			} else {
				e.Offset = -1
			}
			out = append(out, e)
		}
	}
	walk(&root, "")
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// Summary 是一个 asar 的概要：文件数、总体积、版本目录。
type Summary struct {
	Path        string   `json:"path"`
	Files       int      `json:"files"`
	Bytes       int64    `json:"bytes"`
	VersionDirs []string `json:"versionDirs"`
}

var semverSegRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// Summarize 给面板一个能一眼看懂的概览。
//
// 版本目录单独拎出来：沙箱内核版本决定了「命令审计日志写多少」，
// 用升级它来判断行为有没有变，比读 release notes 靠谱。
func Summarize(entries []Entry) Summary {
	s := Summary{Files: len(entries)}
	seen := map[string]bool{}
	for _, e := range entries {
		s.Bytes += e.Size
		for _, seg := range versionDirsOf(e.Path) {
			if !seen[seg] {
				seen[seg] = true
				s.VersionDirs = append(s.VersionDirs, seg)
			}
		}
	}
	sort.Strings(s.VersionDirs)
	return s
}

// versionDirsOf 从路径里抽出 sandbox/x.y.z 与 cli/x.y.z。
//
// 例：cli/vendor/sandbox/5.9.5/sandbox-center.exe → sandbox/5.9.5
// 只要「sandbox|cli 后面紧跟版本号」这一段，别把 renderer/assets 也当成组件。
func versionDirsOf(p string) []string {
	parts := strings.Split(p, "/")
	var out []string
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] != "sandbox" && parts[i] != "cli" {
			continue
		}
		if semverSegRe.MatchString(parts[i+1]) {
			out = append(out, parts[i]+"/"+parts[i+1])
		}
	}
	return out
}

// Diff 是两个版本的差异。
type Diff struct {
	Old     Summary        `json:"old"`
	New     Summary        `json:"new"`
	Added   []Entry        `json:"added"`
	Removed []Entry        `json:"removed"`
	Changed []ChangedEntry `json:"changed"`
}

// ChangedEntry 带旧体积，界面上显示 "199.5 MB → 204.5 MB"。
type ChangedEntry struct {
	Path    string `json:"path"`
	OldSize int64  `json:"oldSize"`
	NewSize int64  `json:"newSize"`
}

// Compare 逐文件比对。优先用头部里的 SHA256；没有就退化成 size。
func Compare(oldEntries, newEntries []Entry) Diff {
	oldMap := make(map[string]Entry, len(oldEntries))
	for _, e := range oldEntries {
		oldMap[e.Path] = e
	}
	var d Diff
	seen := make(map[string]bool, len(newEntries))
	for _, e := range newEntries {
		seen[e.Path] = true
		prev, ok := oldMap[e.Path]
		if !ok {
			d.Added = append(d.Added, e)
			continue
		}
		if prev.SHA256 != "" && e.SHA256 != "" {
			if prev.SHA256 != e.SHA256 {
				d.Changed = append(d.Changed, ChangedEntry{e.Path, prev.Size, e.Size})
			}
			continue
		}
		if prev.Size != e.Size {
			d.Changed = append(d.Changed, ChangedEntry{e.Path, prev.Size, e.Size})
		}
	}
	for _, e := range oldEntries {
		if !seen[e.Path] {
			d.Removed = append(d.Removed, e)
		}
	}
	sortBySize(d.Added)
	sortBySize(d.Removed)
	sort.Slice(d.Changed, func(i, j int) bool { return d.Changed[i].NewSize > d.Changed[j].NewSize })
	d.Old = Summarize(oldEntries)
	d.New = Summarize(newEntries)
	return d
}

func sortBySize(list []Entry) {
	sort.Slice(list, func(i, j int) bool { return list[i].Size > list[j].Size })
}

// Extract 把一个条目解出来（unpacked 的取不到，直接报错说明去哪找）。
func Extract(asarPath, inner, outDir string) (string, error) {
	entries, err := Parse(asarPath)
	if err != nil {
		return "", err
	}
	inner = strings.TrimPrefix(inner, "/")
	var target *Entry
	for i := range entries {
		if entries[i].Path == inner {
			target = &entries[i]
			break
		}
	}
	if target == nil {
		return "", fmt.Errorf("asar 里没有 %s", inner)
	}
	if target.Unpacked {
		return "", fmt.Errorf("%s 是 unpacked 的，实体在 app.asar.unpacked/ 下", inner)
	}
	f, err := os.Open(asarPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Seek(target.Offset, io.SeekStart); err != nil {
		return "", err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	outPath := filepath.Join(outDir, filepath.Base(target.Path))
	out, err := os.Create(outPath)
	if err != nil {
		return "", err
	}
	defer out.Close()
	if _, err := io.CopyN(out, f, target.Size); err != nil {
		return "", err
	}
	return outPath, nil
}

// Find7z 找 7-Zip。找不到返回空串——调用方必须给出可读的提示，别假装解开。
func Find7z() string {
	if p, err := exec.LookPath("7z"); err == nil {
		return p
	}
	candidates := []string{
		`C:\Program Files\7-Zip\7z.exe`,
		`C:\Program Files (x86)\7-Zip\7z.exe`,
		`D:\Tools\7-Zip\7z.exe`,
		// 实测可用的两个「顺带装上的」7z：NVIDIA App 自带完整版，oopz 自带 7za
		`C:\Program Files\NVIDIA Corporation\NVIDIA App\7z.exe`,
		`D:\Tools\oopz\7za.exe`,
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// UnpackInstaller 解 NSIS 安装包并返回里面所有 app.asar 路径（通常一个）。
//
// nested 是 electron-builder 的第二层：$PLUGINSDIR/app-64.7z。7z 在个别条目
// （另一架构的预编译件）上会返回 2，但 app.asar 往往已经解出来了，所以
// 这里把非零退出当成警告继续找，只有找不到 app.asar 才算失败。
func UnpackInstaller(exe, outDir string) ([]string, []string, error) {
	sevenZip := Find7z()
	if sevenZip == "" {
		return nil, nil, errors.New("没找到 7-Zip：桌面版安装包是 NSIS（7z 压缩块），装一个 7-Zip 再试")
	}
	var warnings []string
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, nil, err
	}
	if err := run7z(sevenZip, outDir, exe); err != nil {
		warnings = append(warnings, "外层解包: "+err.Error())
	}

	var nested []string
	_ = filepath.WalkDir(outDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := strings.ToLower(d.Name())
		if name == "app-64.7z" || name == "app-32.7z" || name == "app.7z" {
			nested = append(nested, p)
		}
		return nil
	})
	payload := filepath.Join(outDir, "payload")
	for _, nz := range nested {
		if err := os.MkdirAll(payload, 0o755); err != nil {
			return nil, warnings, err
		}
		if err := run7z(sevenZip, payload, nz); err != nil {
			warnings = append(warnings, "内层 "+filepath.Base(nz)+": "+err.Error())
		}
	}

	var asars []string
	_ = filepath.WalkDir(outDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.EqualFold(d.Name(), "app.asar") {
			asars = append(asars, p)
		}
		return nil
	})
	sort.Strings(asars)
	if len(asars) == 0 {
		return nil, warnings, errors.New("解开了但没有 app.asar：可能是新的打包格式")
	}
	// 套娃那层解出来的排前面：那才是真正的应用代码
	sort.SliceStable(asars, func(i, j int) bool {
		return strings.Contains(asars[i], "payload") && !strings.Contains(asars[j], "payload")
	})
	return asars, warnings, nil
}

func run7z(sevenZip, outDir, archive string) error {
	cmd := exec.Command(sevenZip, "x", "-y", "-o"+outDir, archive)
	cmd.SysProcAttr = hiddenSysProcAttr()
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 600 {
			msg = msg[:600] + "…"
		}
		return fmt.Errorf("%v（7z 输出：%s）", err, msg)
	}
	return nil
}

// SHA256File 给安装包做完整性校验用：面板里显示，和 winget 清单对得上才敢解。
func SHA256File(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
