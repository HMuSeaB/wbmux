//go:build linux

package clientproc

import (
	"os"
	"path/filepath"
	"testing"
)

func fakeProc(t *testing.T, procs map[string]struct{ exe, cmdline string }) {
	t.Helper()
	root := t.TempDir()
	for pid, p := range procs {
		dir := filepath.Join(root, pid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p.exe, filepath.Join(dir, "exe")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(p.cmdline), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 非 PID 目录应被忽略。
	_ = os.MkdirAll(filepath.Join(root, "self"), 0o755)
	prev := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = prev })
}

func TestNormalizeName(t *testing.T) {
	cases := map[string]string{
		"WorkBuddy":                "workbuddy",
		"WorkBuddy.exe":            "workbuddy",
		"WorkBuddyAI":              "workbuddy-ai",
		"WorkBuddyAI.exe":          "workbuddy-ai",
		"workbuddy":                "workbuddy",
		"workbuddy-ai":             "workbuddy-ai",
		"/opt/WorkBuddy/workbuddy": "workbuddy",
	}
	for in, want := range cases {
		if got := normalizeName(in); got != want {
			t.Errorf("normalizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInspectLinuxMainProcessOnly(t *testing.T) {
	fakeProc(t, map[string]struct{ exe, cmdline string }{
		"111": {"/opt/WorkBuddy/workbuddy", "/opt/WorkBuddy/workbuddy\x00--user-data-dir=/home/u/.workbuddy\x00"},
		"112": {"/opt/WorkBuddy/workbuddy", "/opt/WorkBuddy/workbuddy\x00--type=renderer\x00"},
		"113": {"/opt/WorkBuddy/workbuddy", "/opt/WorkBuddy/workbuddy\x00--type=gpu-process\x00"},
		"221": {"/opt/WorkBuddyAI/workbuddy-ai", "/opt/WorkBuddyAI/workbuddy-ai\x00"},
		"331": {"/usr/bin/other", "/usr/bin/other\x00"},
	})

	st := Inspect("WorkBuddy")
	if !st.Running || len(st.PIDs) != 1 || st.PIDs[0] != 111 {
		t.Errorf("国内版应只报主进程 111，得到 %+v", st)
	}
	st = Inspect("WorkBuddyAI.exe")
	if !st.Running || len(st.PIDs) != 1 || st.PIDs[0] != 221 {
		t.Errorf("国际版应只报主进程 221，得到 %+v", st)
	}
	if st := Inspect("nonexistent"); st.Running {
		t.Errorf("不存在的进程不应报运行: %+v", st)
	}
}
