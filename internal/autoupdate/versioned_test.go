package autoupdate

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestNewerVersionedResidues 按当前版本筛出更高版本目录与对应 stub。
func TestNewerVersionedResidues(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string) {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("versions/5.12.0")
	mk("versions/5.13.2")
	mk("versions/5.14.1")
	mk("versions/.5.14.1.stub")
	mk("versions/.5.13.2.stub")
	mk("versions/.5.15.0.stub")

	got := NewerVersionedResidues(root, "5.13.2")
	want := map[string]bool{
		filepath.Join(root, "versions", "5.14.1"):       true,
		filepath.Join(root, "versions", ".5.14.1.stub"): true,
		filepath.Join(root, "versions", ".5.15.0.stub"): true,
	}
	if len(got) != len(want) {
		t.Fatalf("residues = %v，期望 %d 项", got, len(want))
	}
	for _, p := range got {
		if !want[p] {
			t.Errorf("意外的残留项: %s", p)
		}
	}
}

// TestQuarantineNewerVersioned 把更高版本目录、stub 与 pending 激活记录搬进隔离目录，当前版本保持不动。
func TestQuarantineNewerVersioned(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "versions", "5.13.2", "WorkBuddy-app.exe"), "cur")
	writeFile(t, filepath.Join(root, "versions", "5.14.1", "WorkBuddy-app.exe"), "new")
	writeFile(t, filepath.Join(root, "versions", ".5.14.1.stub", "WorkBuddy.exe"), "stub")
	writeFile(t, filepath.Join(root, "activation.record"), "WB-ACTIVATION-1\n4\npending\n5.14.1\n5.13.2\n1")

	dest := filepath.Join(root, ".wbmux-quarantine", "t1")
	moved, err := QuarantineNewerVersioned(root, "5.13.2", dest)
	if err != nil {
		t.Fatalf("QuarantineNewerVersioned: %v", err)
	}
	if len(moved) != 3 { // 5.14.1 + .5.14.1.stub + activation.record
		t.Fatalf("应移动 3 项，实际 %v", moved)
	}
	if _, err := os.Stat(filepath.Join(root, "versions", "5.14.1")); !os.IsNotExist(err) {
		t.Error("5.14.1 应从 versions 移走")
	}
	if _, err := os.Stat(filepath.Join(root, "versions", ".5.14.1.stub")); !os.IsNotExist(err) {
		t.Error("stub 应从 versions 移走")
	}
	if _, err := os.Stat(filepath.Join(root, "versions", "5.13.2", "WorkBuddy-app.exe")); err != nil {
		t.Errorf("当前版本不应被动: %v", err)
	}
	if got := readFile(t, filepath.Join(dest, "5.14.1", "WorkBuddy-app.exe")); got != "new" {
		t.Errorf("隔离目录内容不对: %q", got)
	}
	if got := readFile(t, filepath.Join(dest, ".5.14.1.stub", "WorkBuddy.exe")); got != "stub" {
		t.Errorf("隔离目录 stub 内容不对: %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "activation.record")); !os.IsNotExist(err) {
		t.Error("pending 的 activation.record 应被停用（改名）")
	}
	if _, err := os.Stat(filepath.Join(root, "activation.record.wbmux-quarantined")); err != nil {
		t.Errorf("应保留停用后的激活记录: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "activation.record.orig")); err != nil {
		t.Errorf("隔离目录应备份原 activation.record: %v", err)
	}
}

// TestQuarantineKeepsHealthyRecord healthy 激活记录不被动。
func TestQuarantineKeepsHealthyRecord(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "versions", "5.13.2", "WorkBuddy-app.exe"), "cur")
	writeFile(t, filepath.Join(root, "versions", "5.14.1", "WorkBuddy-app.exe"), "new")
	writeFile(t, filepath.Join(root, "activation.record"), "WB-ACTIVATION-1\n4\nhealthy\n5.13.2\n5.13.2\n0")

	dest := filepath.Join(root, ".wbmux-quarantine", "t2")
	moved, err := QuarantineNewerVersioned(root, "5.13.2", dest)
	if err != nil {
		t.Fatalf("QuarantineNewerVersioned: %v", err)
	}
	if len(moved) != 1 {
		t.Fatalf("只应移动 5.14.1，实际 %v", moved)
	}
	if _, err := os.Stat(filepath.Join(root, "activation.record")); err != nil {
		t.Errorf("healthy 记录不应被动: %v", err)
	}
}

// TestQuarantineNoopWhenNoNewer 没有更高版本时不动任何文件。
func TestQuarantineNoopWhenNoNewer(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "versions", "5.13.2", "WorkBuddy-app.exe"), "cur")
	if moved, err := QuarantineNewerVersioned(root, "5.13.2", filepath.Join(root, "q")); err != nil || len(moved) != 0 {
		t.Fatalf("无更高版本时应无操作，得到 moved=%v err=%v", moved, err)
	}
	if _, err := os.Stat(filepath.Join(root, "q")); !os.IsNotExist(err) {
		t.Error("无操作时不该创建隔离目录")
	}
}

// TestDefaultUpdatePathsIncludesVersionedCache 5.13+ 新缓存目录必须进了默认锁定清单。
func TestDefaultUpdatePathsIncludesVersionedCache(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("版本化缓存目录是 Windows 更新器的路径")
	}
	paths := DefaultUpdatePaths()
	want := filepath.Join(os.TempDir(), "workbuddy-update-x64-workbuddy")
	found := false
	for _, p := range paths {
		if strings.EqualFold(p, want) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("DefaultUpdatePaths 缺少 %s：%v", want, paths)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// 防止未使用告警（time 在 TimestampedQuarantineDir 里用）。
func TestTimestampedQuarantineDir(t *testing.T) {
	got := TimestampedQuarantineDir(filepath.Join("Apps", "WorkBuddy"), time.Date(2026, 12, 26, 18, 54, 0, 0, time.UTC))
	want := filepath.Join("Apps", "WorkBuddy", ".wbmux-quarantine", "20261226-185400")
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
}
