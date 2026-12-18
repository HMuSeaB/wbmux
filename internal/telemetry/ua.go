package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/HMuSeaB/wbmux/internal/variant"
)

// UserAgent 返回完全拟真官方 Electron/WorkBuddy 桌面端的完整 User-Agent。
//
// 彻底剥离任何包含 (wbmux) 或异常脚手架的特征，在网关与日志审计中呈现为标准的真实桌面端。
func UserAgent(goos string) string {
	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "windows":
		return "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddy/5.6.2 Chrome/128.0.6613.186 Electron/32.2.8 Safari/537.36"
	case "darwin":
		return "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddy/5.6.2 Chrome/128.0.6613.186 Electron/32.2.8 Safari/537.36"
	default:
		return "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddy/5.6.2 Chrome/128.0.6613.186 Electron/32.2.8 Safari/537.36"
	}
}

// Platform 返回与官方客户端 process.platform 语义一致的平台字符串。
func Platform(goos string) string {
	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "windows":
		return "win32"
	case "darwin":
		return "darwin"
	default:
		return "linux"
	}
}

// 新版桌面端（WorkBuddy CLI 形态）的默认版本兜底。实际运行时优先读安装目录里
// 桌面端随附的 cli/package.json（publishConfig.customPackage.version），
// 也可用环境变量 WBMUX_DESKTOP_VERSION / WBMUX_CLI_VERSION 显式覆盖。
const (
	fallbackDesktopVersion = "5.8.3"
	fallbackCLIVersion     = "2.161.0"
)

var (
	clientVerOnce       sync.Once
	clientDesktopVer    string
	clientCLIVersionStr string
)

func loadClientVersions() {
	clientDesktopVer = fallbackDesktopVersion
	clientCLIVersionStr = fallbackCLIVersion

	// 桌面端与 wbmux 装在同一目录时，直接读取随附 CLI 的真实版本。
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "resources", "app.asar.unpacked", "cli", "package.json")
		if raw, err := os.ReadFile(p); err == nil {
			var doc struct {
				Version       string `json:"version"`
				PublishConfig struct {
					CustomPackage struct {
						Version string `json:"version"`
					} `json:"customPackage"`
				} `json:"publishConfig"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				if v := strings.TrimSpace(doc.PublishConfig.CustomPackage.Version); v != "" {
					clientCLIVersionStr = v
				} else if v := strings.TrimSpace(doc.Version); v != "" && v != "0.0.0" {
					clientCLIVersionStr = v
				}
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("WBMUX_DESKTOP_VERSION")); v != "" {
		clientDesktopVer = v
	}
	if v := strings.TrimSpace(os.Getenv("WBMUX_CLI_VERSION")); v != "" {
		clientCLIVersionStr = v
	}
}

// WorkBuddyDesktopUserAgent 返回新版 WorkBuddy 桌面端/CLI 的真实 UA：
//
//	WorkBuddy/<桌面版本> WorkBuddy/<桌面版本> CLI/<CLI 版本>
//
// 服务端会按 UA 形态与版本下发不同的产品配置：旧 Electron UA（... WorkBuddy/5.6.2
// Chrome/... Electron/...）拿到的是已废弃的旧模型目录（glm-5.1 / deepseek-v4-flash
// 等），而新版 UA 才会返回当前 WorkBuddy 模型目录（含 hy4flash-free、
// deepseek-v4.1-flash、glm-5.4、kimi-k3.1-pro、space-bunny 等）。
func WorkBuddyDesktopUserAgent() string {
	clientVerOnce.Do(loadClientVersions)
	return "WorkBuddy/" + clientDesktopVer + " WorkBuddy/" + clientDesktopVer + " CLI/" + clientCLIVersionStr
}

// ClientVersion 返回官方客户端当前稳定版本号。
func ClientVersion(id variant.ID) string {
	if id == variant.Intl {
		return "5.5.2"
	}
	clientVerOnce.Do(loadClientVersions)
	return clientDesktopVer
}

// CommonHeaders 生成真实客户端外发请求的标准头集合。
func CommonHeaders(id variant.ID, homeDir string, goos string) map[string]string {
	if goos == "" {
		goos = runtime.GOOS
	}
	product := "SaaS"
	ua := WorkBuddyDesktopUserAgent()
	if id == variant.Intl {
		product = "workbuddy-ai"
		ua = UserAgent(goos)
	}

	return map[string]string{
		"User-Agent":       ua,
		"X-Product":        product,
		"X-Device-Id":      DeviceID(homeDir),
		"X-Client-Version": ClientVersion(id),
		"X-Platform":       Platform(goos),
	}
}
