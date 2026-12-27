package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/autoupdate"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestClientUpdatePolicyAutoDetectAndCustomPath(t *testing.T) {
	restoreRoot := config.SetRoot(t.TempDir())
	defer restoreRoot()
	// 物理锁按 os.TempDir() 找更新缓存：测试隔离临时目录，避免清掉本机真实缓存。
	tmp := t.TempDir()
	t.Setenv("TEMP", tmp)
	t.Setenv("TMP", tmp)

	fakeHome := t.TempDir()
	// 模拟国内版数据目录
	fakeCNDataDir := filepath.Join(fakeHome, ".workbuddy")
	_ = os.MkdirAll(fakeCNDataDir, 0o755)

	probe := &variant.Probe{
		Home: fakeHome,
		Exists: func(p string) bool {
			_, err := os.Stat(p)
			return err == nil
		},
	}

	srv, err := New(Options{Token: "test-token", Probe: probe})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1. GET 初始状态：未开启，但应自动探测到国内版数据目录对应的 app-config.json
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/client-update", nil)
	srv.handleClientUpdatePolicy(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/client-update 状态码 = %d", rec.Code)
	}
	var res ClientUpdateResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if res.Enabled {
		t.Errorf("默认状态应为 false")
	}
	if len(res.Targets) == 0 {
		t.Fatalf("应自动探测到 .workbuddy 目标")
	}
	cnTarget := res.Targets[0]
	if !strings.Contains(cnTarget.Path, ".workbuddy") {
		t.Errorf("目标路径应包含 .workbuddy: %s", cnTarget.Path)
	}

	// 2. POST 开启保护，应写入并返回已开启，note 应提示成功保护
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/client-update", strings.NewReader(`{"enabled":true}`))
	srv.handleClientUpdatePolicy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/client-update 状态码 = %d: %s", rec.Code, rec.Body.String())
	}
	res = ClientUpdateResult{}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if !res.Enabled {
		t.Errorf("开启后 Enabled 应为 true")
	}
	if res.ModifiedCount != 1 {
		t.Errorf("首次写入 ModifiedCount 期望 1，得到 %d", res.ModifiedCount)
	}
	if strings.Contains(res.Note, "未检测到本地客户端目录") {
		t.Errorf("探测到了目录，Note 不应报未检测到: %s", res.Note)
	}

	// 验证文件真实落盘
	raw, err := os.ReadFile(cnTarget.Path)
	if err != nil {
		t.Fatalf("无法读取写入的 app-config.json: %v", err)
	}
	if !strings.Contains(string(raw), `"startupForceAutoUpdate": false`) && !strings.Contains(string(raw), `"startupForceAutoUpdate":false`) {
		t.Fatalf("写入的文件未包含 startupForceAutoUpdate: false: %s", string(raw))
	}

	// 3. 再次 POST 开启（幂等），ModifiedCount 应为 0，但 Note 绝不能误报“未检测到本地客户端目录”
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/client-update", strings.NewReader(`{"enabled":true}`))
	srv.handleClientUpdatePolicy(rec, req)
	res = ClientUpdateResult{}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if strings.Contains(res.Note, "未检测到本地客户端目录") {
		t.Errorf("幂等再次开启时，Note 误报未检测到目录: %s", res.Note)
	}
	if !strings.Contains(res.Note, "配置已生效") {
		t.Errorf("Note 应提示配置已生效: %s", res.Note)
	}

	// 4. 自定义路径测试：提供一个非标准目录
	customDir := t.TempDir()
	rec = httptest.NewRecorder()
	reqBody, _ := json.Marshal(map[string]any{
		"enabled":    true,
		"customPath": customDir,
	})
	req = httptest.NewRequest(http.MethodPost, "/api/client-update", strings.NewReader(string(reqBody)))
	srv.handleClientUpdatePolicy(rec, req)
	res = ClientUpdateResult{}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)

	// 应该包含 custom 目标并在 customDir/app/app-config.json 生成了配置
	customAppConfig := filepath.Join(customDir, "app", "app-config.json")
	if _, err := os.Stat(customAppConfig); err != nil {
		t.Fatalf("自定义路径下未生成 app/app-config.json: %v", err)
	}
	rawCustom, _ := os.ReadFile(customAppConfig)
	if !strings.Contains(string(rawCustom), "startupForceAutoUpdate") {
		t.Errorf("自定义配置未正确写入: %s", string(rawCustom))
	}

	// 5. POST 关闭保护，恢复官方原生策略（键被删除）
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/client-update", strings.NewReader(`{"enabled":false}`))
	srv.handleClientUpdatePolicy(rec, req)
	rawAfter, _ := os.ReadFile(cnTarget.Path)
	if strings.Contains(string(rawAfter), autoupdate.Key) {
		t.Errorf("关闭保护后，键应被彻底删除: %s", string(rawAfter))
	}
}

// TestVersionedLayoutsFallbackWithoutHostExe hostExe 为空（新用户默认）时，
// 回退到探测结果定位版本化安装，并按 activation.record 的 healthy 版本取当前版本，
// 不会把滞留的 5.14.1 当成当前版本。
func TestVersionedLayoutsFallbackWithoutHostExe(t *testing.T) {
	restoreRoot := config.SetRoot(t.TempDir())
	defer restoreRoot()
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cfg.HostVariant = "cn"
	if err := config.Save(cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}

	root := t.TempDir()
	install := filepath.Join(root, "WorkBuddy")
	write := func(p string, body ...string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		content := "stub"
		if len(body) > 0 {
			content = body[0]
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(install, "WorkBuddy.exe")) // 根目录启动器
	writeVersion := func(ver string) {
		vd := filepath.Join(install, "versions", ver)
		write(filepath.Join(vd, "WorkBuddy-app.exe"))
		write(filepath.Join(vd, "resources", "app.asar"))
		write(filepath.Join(vd, "resources", "app.asar.unpacked", "cli", "product.json"))
	}
	writeVersion("5.13.2")
	writeVersion("5.14.1")
	write(filepath.Join(install, "activation.record"), "WB-ACTIVATION-1\n4\nhealthy\n5.13.2\n-\n0\n")

	home := filepath.Join(root, "home")
	write(filepath.Join(home, ".workbuddy", "settings.json"),
		`{"officeFileAssociationsRepairMarker":"v3:win32:5.13.2:`+
			strings.ReplaceAll(filepath.Join(install, "WorkBuddy.exe"), `\`, `\\`)+`:WorkBuddy:aac"}`)

	probe := &variant.Probe{
		GOOS:     "windows",
		Home:     home,
		Getenv:   func(string) string { return "" },
		Exists:   func(p string) bool { _, err := os.Stat(p); return err == nil },
		ReadFile: os.ReadFile,
		ReadDir:  os.ReadDir,
	}
	srv, err := New(Options{Token: "test-token", Probe: probe})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	layouts := srv.versionedLayouts()
	if len(layouts) != 1 {
		t.Fatalf("应有 1 处版本化布局，实际 %v", layouts)
	}
	if layouts[0].InstallRoot != install {
		t.Errorf("InstallRoot = %q，期望 %q", layouts[0].InstallRoot, install)
	}
	if layouts[0].CurrentVersion != "5.13.2" {
		t.Errorf("CurrentVersion = %q，期望 5.13.2（应跟随 activation.record）", layouts[0].CurrentVersion)
	}
}
