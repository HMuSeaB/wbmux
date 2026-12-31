// Package config 管理 wbmux 自身的持久化设置。
//
// 所有状态都放在用户主目录下的 ~/.wbmux/，不写入任何客户端目录。
package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/HMuSeaB/wbmux/internal/models"
)

var (
	configFileMu    sync.Mutex
	initialRealHome = func() string {
		h, _ := os.UserHomeDir()
		return h
	}()
)

// DirName 是设置目录名。
const DirName = ".wbmux"

// Config 是持久化设置。
type Config struct {
	// HostVariant 指定用哪一套安装作为宿主程序，取值为 cn 或 intl。
	// 留空时默认 cn。
	HostVariant string `json:"hostVariant,omitempty"`
	// HostExe 是宿主主程序的绝对路径。留空时自动探测。
	HostExe string `json:"hostExe,omitempty"`
	// ExtraEndpoints 会被追加进生成配置的 officialEndpoints。
	ExtraEndpoints []string `json:"extraEndpoints,omitempty"`

	// DisableAutoUpdate 控制生成配置里 `updates.startupForceAutoUpdate` 的取值。
	//
	// 本项为可选功能（默认 nil 视为未开启）：不主动触碰客户端原有更新配置。
	// 当用户在界面明确开启（true）时，才会把客户端 app-config.json 的启动更新关掉；
	// 关闭（false）时则执行 Release 恢复客户端官方原生策略。
	DisableAutoUpdate *bool `json:"disableAutoUpdate,omitempty"`

	// CustomClientAppConfigPath 允许用户自定义指定的客户端 app-config.json 或数据目录路径。
	// 留空时自动从官方默认数据目录探测。
	CustomClientAppConfigPath string `json:"customClientAppConfigPath,omitempty"`

	// AutoCheckin 控制"打开界面时自动签到"。
	//
	// 用指针的理由与 DisableAutoUpdate 相同：区分"没设过"与"明确设成 false"。
	// 默认（nil）按**开启**处理——这是用户明确要的行为。
	//
	// 为什么值得单独留一个开关：自动签到会**改账号状态**（领积分、改连签天数）。
	// 这是 wbmux 里少数几个会写远端的地方，把"能不能自动做"交给用户决定比
	// 替他决定合适。
	AutoCheckin *bool `json:"autoCheckin,omitempty"`

	// AutoCleanRecycle 控制"自动清理回收站噪声"。
	//
	// 默认（nil）按**关闭**处理——它会删东西，这种开关不该默认打开。
	//
	// 为什么必须持久化：原本这个开关只存在内存里。用户打开界面勾上，关掉
	// 界面再打开，发现自己被悄悄关掉了——而他的原意是"别再往回收站里塞"。
	// 那种"设置自己会消失"比没有这个设置更糟。
	AutoCleanRecycle *bool `json:"autoCleanRecycle,omitempty"`

	// AutoCleanIntervalMin 是自动清理的间隔（分钟）。nil 表示用默认值。
	//
	// 为什么做成可配：30 分钟对"整天开着电脑"够用，但对"临时盯一会儿"太长——
	// 用户勾上开关后要等半小时才看到第一次效果，会以为没生效。反过来也不该
	// 允许太小：扫一遍回收站要读几千个 $I 元数据，间隔太密纯属空转。
	AutoCleanIntervalMin *int `json:"autoCleanIntervalMin,omitempty"`

	// GUIToken 是图形界面的访问令牌，持久化保存。
	//
	// # 为什么不做成"每次启动随机"
	//
	// 令牌会写进注入到国内客户端的自定义模型条目（作为 API Key）。而客户端
	// 只在启动时读一次 models.json —— 令牌一变，注入的模型立刻变成 403，
	// 用户必须重启客户端。端口同理（URL 里写着端口）。
	// 两者都随机的话，"wbmux 一重启，客户端就得跟着重启"会变成每次都要做的
	// 动作，而用户看到的只是"昨天还好好的，今天又不行了"（2026-09-27 一上午
	// 撞了三次）。
	//
	// # 安全上的代价（有意识地接受）
	//
	// 原来的设计是"令牌每次随机、只在本机回环、外部猜不到"。持久化之后，
	// 一条泄露过的旧令牌仍然有效——所以这个文件必须当凭据看待（见 Save 的
	// 权限处理）。换来的是"重启不再打断使用"。若哪天想收紧，把这一项删掉
	// 即可回到一次性令牌，代价就是客户端要跟着重启。
	GUIToken string `json:"guiToken,omitempty"`
	// GUIAddr 是上次界面实际监听到的地址，下次启动优先沿用它，
	// 好让注入进客户端的 URL 保持有效。端口被占时退回随机端口
	// （那一次仍然需要重启客户端，界面会明说）。
	GUIAddr string `json:"guiAddr,omitempty"`

	// PromptcDir 指向 prompt-compiler 仓库根目录。非空、且 ~/.promptc/run.json
	// 探不到活着的 promptc 数据面时，wbmux 图形界面启动会自动拉起
	// `node scripts/promptc.mjs serve`，退出时一并关掉——用户只开 wbmux
	// 就能点亮顶栏「印谱」入口，不必再手动启动 promptc。
	// 留空（默认）表示不托管；用户自己起过 promptc serve 时也不会重复拉起。
	PromptcDir string `json:"promptcDir,omitempty"`

	// Providers 是"自备 key"（BYOK）的提供方卡片列表。
	//
	// # 为什么需要它
	//
	// 注入到国内客户端的模型原先只有一种来源：借国际 WorkBuddy 账号的凭据
	// 打国际后端。于是"卸载国际客户端""换个账号""想用自己的 key"全都受限。
	// 有了它，代理可以按 id 前缀把请求转给任意 OpenAI 兼容端点，客户端侧
	// 完全无感——注入条目还是指向本机代理，只是代理这次不再借用账号凭据。
	Providers []Provider `json:"providers,omitempty"`

	// SelectedIntlModels 是用户选中的国际端付费/高级模型 ID 列表。
	//
	// 默认情况下 wbmux 只注入国际端限时免费模型（FreeNow），
	// 用户在 WebUI 中快捷勾选某些付费高级模型（如 gpt-5.6, grok-4.7, kimi-k3 等）后，
	// 其 ID 会持久化在此列表中，并由 custommodels.Sync 注入到国内客户端 models.json。
	SelectedIntlModels []string `json:"selectedIntlModels,omitempty"`

	// SelectedCNModels 是用户选中的国内端专属模型 ID 列表（用于反向注入国际版客户端）。
	//
	// 当此列表为空（用户尚未定制）时，wbmux 默认只注入 DefaultCuratedCNModels 精选模型，
	// 避免将全部 30+ 款国内模型全量灌入导致国际版客户端下拉框臃肿杂乱。
	SelectedCNModels []string `json:"selectedCNModels"`

	// ProxyChatRequests 控制大模型聊天请求转发是否使用系统代理（兼容旧开关）。
	ProxyChatRequests *bool `json:"proxyChatRequests,omitempty"`

	// ChatProxyAddr 允许用户自定义指定大模型转发专用的代理端口或地址（例如 7890、127.0.0.1:7890、http://127.0.0.1:7890）。
	// 留空或未配置时默认纯直连（推荐防断连模式）。
	ChatProxyAddr string `json:"chatProxyAddr,omitempty"`

	// AccountModelSelections 记录"把其他账号的哪些模型注入主账号桌面端"的勾选状态。
	// key 为 "<side>:<accountID>"（例如 "intl:acc_xxx" / "cn:acc_yyy"），
	// value 为该账号下被勾选的模型 ID 列表。
	AccountModelSelections map[string][]string `json:"accountModelSelections,omitempty"`

	// FailoverSwitchActive 控制多国际账号在 429/402 故障转移时是否自动切换主账号。
	//
	// nil（未设置）或 false 时只对本次请求换号并在内存记冷却，不改 vault 的 active
	// 主账号、不写盘（B 模式，默认）。
	// 显式设为 true 时换到健康备用账号重发后，把新账号写盘为 active 主账号（A 模式）。
	FailoverSwitchActive *bool `json:"failoverSwitchActive,omitempty"`
}

// ProviderIDPrefix 是注入条目 id 里"自备提供方"那一段的前缀。
//
// 形状：ProviderIDPrefix + <提供方 id> + "-" + <上游模型名>。
// 代理靠它决定把请求转给谁（见 webui.resolveRoute）。
const ProviderIDPrefix = "wbmux-byok-"

// Provider 是一张自备提供方卡片。
type Provider struct {
	// ID 是短标识（p1、p2…），只用于生成注入条目 id 与路由，界面不强调它。
	ID string `json:"id"`
	// Name 是显示名，会出现在国内客户端的模型选择器里。
	Name string `json:"name"`
	// BaseURL 是完整的补全端点（形如 https://api.example.com/v1/chat/completions）。
	// 要完整端点而不是 base：各家路径不统一，替人拼路径迟早拼错。
	BaseURL string `json:"baseURL"`
	// APIKey 是上游凭据。与界面令牌同级对待（设置文件已 0600）。
	APIKey string `json:"apiKey"`
	// Models 是要注入的模型 id 列表（上游认的那个名字，如 deepseek-chat）。
	Models []string `json:"models,omitempty"`
	// MaxInputTokens / MaxOutputTokens 会写进注入条目，缺省不写。
	MaxInputTokens  int `json:"maxInputTokens,omitempty"`
	MaxOutputTokens int `json:"maxOutputTokens,omitempty"`
	// SupportsToolCall / SupportsImages 用指针区分"没设"与"设成 false"：
	// 没设时按"支持工具、不支持图片"处理——这是能干活的最小假设，
	// 而写错成 false 的代价是客户端会把请求体里的 tools 删掉。
	SupportsToolCall *bool `json:"supportsToolCall,omitempty"`
	SupportsImages   *bool `json:"supportsImages,omitempty"`
}

// EntryPrefix 返回这个提供方的注入条目前缀。
func (p Provider) EntryPrefix() string { return ProviderIDPrefix + p.ID + "-" }

// ToolsSupported 报告是否声明支持工具调用（缺省为真）。
func (p Provider) ToolsSupported() bool {
	return p.SupportsToolCall == nil || *p.SupportsToolCall
}

// ImagesSupported 报告是否声明支持图片（缺省为假）。
func (p Provider) ImagesSupported() bool {
	return p.SupportsImages != nil && *p.SupportsImages
}

// Validate 检查这张卡能不能用。返回的错误直接给用户看，所以要写人话。
func (p Provider) Validate() error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("请填一个名字")
	}
	raw := strings.TrimSpace(p.BaseURL)
	if raw == "" {
		return fmt.Errorf("请填接口地址")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("接口地址要形如 https://api.example.com/v1/chat/completions（只支持 http/https）")
	}
	if len(p.Models) == 0 {
		return fmt.Errorf("请至少填一个模型名")
	}
	return nil
}

// NextProviderID 生成一个没用过的短 id。
func NextProviderID(existing []Provider) string {
	used := map[string]bool{}
	for _, p := range existing {
		used[p.ID] = true
	}
	for i := 1; ; i++ {
		id := fmt.Sprintf("p%d", i)
		if !used[id] {
			return id
		}
	}
}

// FindProvider 按 id 找提供方；找不到返回 nil。
func FindProvider(list []Provider, id string) *Provider {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

// UpsertProvider 写入或替换一张卡片，返回新的列表。
func UpsertProvider(list []Provider, p Provider) []Provider {
	out := make([]Provider, 0, len(list)+1)
	replaced := false
	for _, old := range list {
		if old.ID == p.ID {
			out = append(out, p)
			replaced = true
			continue
		}
		out = append(out, old)
	}
	if !replaced {
		out = append(out, p)
	}
	return out
}

// RemoveProvider 删掉一张卡片，返回新的列表与是否找到。
func RemoveProvider(list []Provider, id string) ([]Provider, bool) {
	out := make([]Provider, 0, len(list))
	found := false
	for _, p := range list {
		if p.ID == id {
			found = true
			continue
		}
		out = append(out, p)
	}
	return out, found
}

// rootOverride 允许把设置目录临时指向别处，供测试使用。
//
// 存在的理由：runner 与 webui 的测试需要走完整的"生成配置 → 回读校验"路径，
// 若设置目录固定读真实主目录，测试就会写进用户的 ~/.wbmux，还会被
// 用户自己的设置影响。跨包测试访问不到未导出符号，因此这个接缝必须导出。
//
// 生产代码从不设置它，对真实行为没有影响。
var rootOverride string

// SetRoot 把设置目录改到 dir，返回恢复原值的函数。
//
// 仅供测试。调用方必须 defer 恢复，否则会影响同进程内的其它用例。
func SetRoot(dir string) (restore func()) {
	prev := rootOverride
	rootOverride = dir
	return func() { rootOverride = prev }
}

// GuardRealWrite 在**测试里**拦下"往真实设置目录写"这件事。
//
// 背景（2026-09-28 真实事故）：几个用例通过 config.SetRoot 把设置目录指到
// 临时目录，但只要有另一条用例在它之后 restore（或跑了并行用例），全局就
// 退回真实的 ~/.wbmux——于是测试会把**用户的程序**覆盖掉。当晚
// `~/.wbmux/bin/wbmux.exe` 被写成测试二进制就是这么来的。
//
// 用法：真正落盘前调一次，路径落在真实设置目录下就 panic（测试里直接失败，
// 比事后发现用户数据被改好得多）。
func GuardRealWrite(path string) {
	if !inTestBinary() {
		return
	}
	if rootOverride != "" || initialRealHome == "" {
		return // 已被隔离到临时目录，放行
	}
	real := filepath.Join(initialRealHome, DirName)
	cleanReal := filepath.Clean(real)
	cleanPath := filepath.Clean(path)
	if cleanPath == cleanReal || strings.HasPrefix(cleanPath, cleanReal+string(filepath.Separator)) {
		panic("测试试图往真实设置目录写文件：" + path)
	}
}

// Dir 返回设置目录，不保证已存在。
func Dir() (string, error) {
	if rootOverride != "" {
		return rootOverride, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法确定用户主目录: %w", err)
	}
	return filepath.Join(home, DirName), nil
}

// Path 返回设置文件路径。
func Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// CacheDir 返回生成配置的存放目录。
//
// 与设置文件分开，便于整目录清理而不会误删用户设置。
func CacheDir() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "generated"), nil
}

// Load 读取设置；文件不存在时返回零值而非错误，
// 让首次运行无需任何初始化步骤。
func Load() (Config, error) {
	p, err := Path()
	if err != nil {
		return Config{}, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, nil
		}
		return Config{}, fmt.Errorf("读取设置失败: %w", err)
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, fmt.Errorf("解析 %s 失败: %w", p, err)
	}
	return c, nil
}

// Save 原子写入设置文件（带进程内互斥与唯一临时文件，防止并发连点冲突）。
func Save(c Config) error {
	configFileMu.Lock()
	defer configFileMu.Unlock()

	dir, err := Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建设置目录失败: %w", err)
	}

	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化设置失败: %w", err)
	}
	raw = append(raw, '\n')

	return writeConfigLocked(dir, raw)
}

// RemoveAccountModelSelection changes only the selected account key; preserve
// unknown future settings and other sources rather than round-tripping through Config.
func RemoveAccountModelSelection(key string) error {
	configFileMu.Lock()
	defer configFileMu.Unlock()
	p, err := Path()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return fmt.Errorf("设置文件不是有效对象，拒绝覆盖")
	}
	field, ok := obj["accountModelSelections"]
	if !ok {
		return nil
	}
	var selections map[string]json.RawMessage
	if err := json.Unmarshal(field, &selections); err != nil || selections == nil {
		return fmt.Errorf("模型勾选不是有效对象，拒绝覆盖")
	}
	if _, ok := selections[key]; !ok {
		return nil
	}
	delete(selections, key)
	if len(selections) == 0 {
		delete(obj, "accountModelSelections")
	} else {
		obj["accountModelSelections"], err = json.Marshal(selections)
		if err != nil {
			return err
		}
	}
	next, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	return writeConfigLocked(filepath.Dir(p), append(next, 10))
}

func writeConfigLocked(dir string, raw []byte) error {
	p := filepath.Join(dir, "config.json")
	GuardRealWrite(p)
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时设置文件失败: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return fmt.Errorf("写入设置失败: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("刷盘设置失败: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("关闭临时设置文件失败: %w", err)
	}
	// 0600：这个文件里有界面令牌（见 GUIToken 的注释），按凭据对待。
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("保存设置失败: %w", err)
	}
	// Windows 上 chmod 只映射只读位，失败也无所谓。
	_ = os.Chmod(p, 0o600)
	return nil
}

// FailoverSwitchActiveOn 返回故障转移时是否自动切换主账号（默认关闭 = 仅本次请求换号）。
func FailoverSwitchActiveOn(c Config) bool {
	return c.FailoverSwitchActive != nil && *c.FailoverSwitchActive
}

// DisableAutoUpdateOn 报告"是否要禁止客户端自动更新"。
//
// 本功能为可选功能（Opt-in）：默认（没设过）按关闭处理，不主动篡改客户端配置。
// 仅当用户在 WebUI 明确开启（*cfg.DisableAutoUpdate == true）时才生效并压制
// 客户端启动静默更新。
func DisableAutoUpdateOn(cfg Config) bool {
	return cfg.DisableAutoUpdate != nil && *cfg.DisableAutoUpdate
}

// ProxyChatRequestsOn 报告"大模型转发是否使用系统代理"。
//
// 遵循防断连原则：未设置（nil）且未配置 ChatProxyAddr 时默认返回 false（直连）。
func ProxyChatRequestsOn(cfg Config) bool {
	if strings.TrimSpace(cfg.ChatProxyAddr) != "" {
		return true
	}
	return cfg.ProxyChatRequests != nil && *cfg.ProxyChatRequests
}

// NormalizeProxyURL 规范化代理地址或端口。
// 支持以下格式：
// - "7890" -> http://127.0.0.1:7890
// - "127.0.0.1:7890" -> http://127.0.0.1:7890
// - "http://127.0.0.1:7890" -> http://127.0.0.1:7890
// - "socks5://127.0.0.1:10808" -> socks5://127.0.0.1:10808
func NormalizeProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	allDigits := true
	for _, c := range raw {
		if c < '0' || c > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		raw = "http://127.0.0.1:" + raw
	} else if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("代理地址格式无效: %w", err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("代理地址缺少主机或端口")
	}
	return u, nil
}

// ChatProxyURL 返回大模型转发当前生效的代理 URL。
func (c Config) ChatProxyURL() (*url.URL, error) {
	if strings.TrimSpace(c.ChatProxyAddr) != "" {
		return NormalizeProxyURL(c.ChatProxyAddr)
	}
	return nil, nil
}

// DefaultCuratedCNModels 是国内端默认精选推荐反向注入的模型 ID 白名单。
// 统一代理自中央模型注册中心 models.DefaultCuratedCNIDs()，彻底消灭信源碎片化。
var DefaultCuratedCNModels = models.DefaultCuratedCNIDs()

// IsCuratedCNModel 判断一个国内模型 ID 是否属于默认精选推荐白名单。
func IsCuratedCNModel(modelID string) bool {
	return models.IsCuratedCN(modelID)
}
