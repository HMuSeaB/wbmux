package asarx

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"testing"
)

// 取本机已装的 asar 做真实回归。CI 上没有这个文件，跳过——
// 但本地每次跑测试都能验证「真头部确实能解析、能按 offset 取文件」。
func installedAsar(t *testing.T) string {
	t.Helper()
	p := `D:\Tools\WorkBuddy\resources\app.asar`
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		t.Skip("本机没有已装 WorkBuddy，跳过真实 asar 回归")
	}
	return p
}

func TestParseInstalledAppAsar(t *testing.T) {
	entries, err := Parse(installedAsar(t))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(entries) < 1000 {
		t.Fatalf("只解析出 %d 个文件，明显不对", len(entries))
	}
	s := Summarize(entries)
	if s.Bytes <= 0 {
		t.Fatal("总体积为 0")
	}
	hasSandbox := false
	for _, v := range s.VersionDirs {
		if strings.HasPrefix(v, "sandbox/") {
			hasSandbox = true
		}
	}
	if !hasSandbox {
		t.Fatalf("没识别出沙箱版本目录：%v", s.VersionDirs)
	}
}

// 取一个小文件解出来，和头部里的 SHA256 对账：
// 这条能同时验证 offset 计算与 Extract，比只测解析强。
func TestExtractMatchesHeaderHash(t *testing.T) {
	entries, err := Parse(installedAsar(t))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	var pick *Entry
	for i := range entries {
		e := entries[i]
		if !e.Unpacked && e.Size > 0 && e.Size < 4096 && e.SHA256 != "" {
			pick = &e
			break
		}
	}
	if pick == nil {
		t.Skip("没找到适合校验的小文件")
	}
	out, err := Extract(installedAsar(t), pick.Path, t.TempDir())
	if err != nil {
		t.Fatalf("解 %s 失败: %v", pick.Path, err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != pick.SHA256 {
		t.Fatalf("%s 解出来的 SHA256 与头部不一致", pick.Path)
	}
}

func TestParseRejectsGarbage(t *testing.T) {
	p := t.TempDir() + "/bad.asar"
	if err := os.WriteFile(p, []byte("not an asar at all, definitely"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(p); err == nil {
		t.Fatal("垃圾文件竟然解析成功了")
	}
}

func TestCompareDetectsEachKind(t *testing.T) {
	old := []Entry{
		{Path: "same.js", Size: 10, SHA256: "aa"},
		{Path: "changed.js", Size: 10, SHA256: "bb"},
		{Path: "gone.js", Size: 20, SHA256: "cc"},
	}
	now := []Entry{
		{Path: "same.js", Size: 10, SHA256: "aa"},
		{Path: "changed.js", Size: 12, SHA256: "dd"},
		{Path: "new.js", Size: 30, SHA256: "ee"},
	}
	d := Compare(old, now)
	if len(d.Added) != 1 || d.Added[0].Path != "new.js" {
		t.Fatalf("新增识别错误: %+v", d.Added)
	}
	if len(d.Removed) != 1 || d.Removed[0].Path != "gone.js" {
		t.Fatalf("删除识别错误: %+v", d.Removed)
	}
	if len(d.Changed) != 1 || d.Changed[0].Path != "changed.js" || d.Changed[0].NewSize != 12 {
		t.Fatalf("变更识别错误: %+v", d.Changed)
	}
}

func TestVersionDirs(t *testing.T) {
	cases := map[string][]string{
		"cli/vendor/sandbox/5.9.5/sandbox-center.exe": {"sandbox/5.9.5"},
		"cli/vendor/ripgrep/x64-win32/rg.exe":         nil,
		"renderer/assets/index-abc.js":                nil,
	}
	for p, want := range cases {
		got := versionDirsOf(p)
		if len(got) != len(want) {
			t.Fatalf("%s → %v，期望 %v", p, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s → %v，期望 %v", p, got, want)
			}
		}
	}
}
