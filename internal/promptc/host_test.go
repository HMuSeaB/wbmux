package promptc

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withTempRunFile(t *testing.T, content string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "run.json")
	if content != "" {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	origRun := runFile
	origLog := logDir
	runFile = func() (string, error) { return p, nil }
	logDir = func() (string, error) { return filepath.Join(dir, "logs"), nil }
	t.Cleanup(func() {
		runFile = origRun
		logDir = origLog
	})
}

func TestEnsureRunningEmptyDirIsNoop(t *testing.T) {
	withTempRunFile(t, "")
	if m := EnsureRunning(""); m != nil {
		t.Fatal("dir 为空不应托管")
	}
}

func TestEnsureRunningMissingScriptIsNoop(t *testing.T) {
	withTempRunFile(t, "")
	if m := EnsureRunning(t.TempDir()); m != nil {
		t.Fatal("没有 scripts/promptc.mjs 的目录不应托管")
	}
}

func TestEnsureRunningSkipsWhenAlreadyAlive(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" && r.Header.Get("X-Promptc-Token") == "tok" {
			_, _ = w.Write([]byte(`{"ok":true,"name":"promptc"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()

	run := fmt.Sprintf(`{"url":%q,"origin":%q,"token":"tok","pid":1}`, ts.URL+"/ui/atelier?t=tok", ts.URL)
	withTempRunFile(t, run)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "promptc.mjs"), []byte("setInterval(()=>{},1000)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if m := EnsureRunning(dir); m != nil {
		t.Fatal("已有活着的 promptc 时不应重复拉起")
	}
}

func TestEnsureRunningSpawnsAndStops(t *testing.T) {
	withTempRunFile(t, "")

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 假 serve：常驻、不写 run.json（Stop 的清理逻辑读不到文件直接跳过）。
	script := "setInterval(() => {}, 1000);\n"
	if err := os.WriteFile(filepath.Join(dir, "scripts", "promptc.mjs"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}

	m := EnsureRunning(dir)
	if m == nil {
		t.Skip("node 不在 PATH 或无法启动，跳过托管集成测试")
	}
	defer m.Stop()

	select {
	case <-m.Done():
		t.Fatal("托管进程应保持运行")
	case <-time.After(300 * time.Millisecond):
	}

	m.Stop()
	select {
	case <-m.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Stop 后托管进程应退出")
	}
	// 幂等：再调一次不应 panic/阻塞。
	m.Stop()
}

func TestKeepRunningStartsAndStopsOnCancel(t *testing.T) {
	withTempRunFile(t, "")

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "promptc.mjs"), []byte("setInterval(() => {}, 1000);\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	logCh := make(chan string, 4)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		KeepRunning(ctx, dir, 100*time.Millisecond, func(format string, args ...any) {
			logCh <- fmt.Sprintf(format, args...)
		})
		close(done)
	}()

	select {
	case msg := <-logCh:
		if !strings.Contains(msg, "已托管") {
			t.Fatalf("首次拉起时日志应写明已托管，得到 %q", msg)
		}
	case <-time.After(2 * time.Second):
		cancel()
		<-done
		t.Skip("node 不在 PATH 或无法启动，跳过 KeepRunning 集成测试")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("取消 ctx 后 KeepRunning 应返回并停掉托管进程")
	}
}
