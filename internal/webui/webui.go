// Package webui 提供内嵌的图形界面。
//
// 界面本身是一份 HTML，通过 //go:embed 编进二进制，因此仍然是单文件分发、
// 零运行时依赖。启动时只在 127.0.0.1 上开一个本地 HTTP 服务，
// 再用系统浏览器打开——不对外监听，不写入任何客户端目录。
//
// 为什么不用原生窗口库：那需要 cgo 与第三方依赖，会让交叉编译失效
// （macOS 的 cgo 二进制没法在 Linux 上产出），而本项目的主要卖点之一
// 就是"零依赖 + 一个 ubuntu runner 出全部平台"。
package webui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/checkin"
	"github.com/HMuSeaB/wbmux/internal/clientproc"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/doctor"
	"github.com/HMuSeaB/wbmux/internal/embedstats"
	"github.com/HMuSeaB/wbmux/internal/growth"
	"github.com/HMuSeaB/wbmux/internal/memory"
	"github.com/HMuSeaB/wbmux/internal/netroute"
	"github.com/HMuSeaB/wbmux/internal/runner"
	"github.com/HMuSeaB/wbmux/internal/sessiontelemetry"
	"github.com/HMuSeaB/wbmux/internal/telemetry"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

//go:embed assets
var assets embed.FS

// DefaultPort 是 wbmux 本地代理与图形界面的首选默认固定端口。
// 避免因每次随机分配端口导致国内客户端 models.json 中的注入端点失效。
const DefaultPort = 35907

// DefaultAddr 是首选默认回环监听地址。
const DefaultAddr = "127.0.0.1:35907"

// Options 是构造服务端的输入。
type Options struct {
	// Version 展示在界面标题旁。
	Version string
	// Addr 是监听地址，留空则用 127.0.0.1:0（由系统分配空闲端口）。
	//
	// 只允许回环地址：这个服务能启动客户端进程，绝不能暴露到局域网。
	Addr string
	// Token 是访问令牌，留空则随机生成。
	Token string
	// Probe 可注入，便于测试。
	Probe *variant.Probe
	// ParentEnv 透传给子进程的环境变量。
	ParentEnv []string
	// IdleTimeout 是无人访问多久后自动关闭，0 表示不自动关闭（现在也是默认）。
	//
	// # 为什么默认改成了 0（2026-09-27）
	//
	// 判活靠页面每 60 秒的心跳，而浏览器会冻结后台标签页（Edge 的"睡眠标签页"、
	// Chrome 的节流）。心跳一停，服务端就把"用户切去干别的了"误判成"没人用了"
	// 然后自我了断——用户看到的是"我没关它，它自己没了"，而且注入到国内客户端的
	// 模型会跟着一起废（客户端连不上本机代理）。
	//
	// 当初设这个超时是为了解决"双击启动留一个看不见的进程"，而那个问题现在由
	// 托盘图标解决了（进程看得见、点得掉；没有托盘的平台保留控制台窗口）。
	// 想要自动退出的仍然可以显式传 --idle 30m。
	IdleTimeout time.Duration

	// Headless 表示"只当转发服务用"：界面请求关闭时**不退出进程**。
	//
	// # 为什么需要它（2026-09-28 用户提出）
	//
	// 界面（浏览器那一页）和转发服务本来是两件事，却一直共享一条命：关掉界面
	// 就等于把注入到国内客户端的模型一起停掉。于是"想刷新一下界面"这种无害
	// 动作会连带断掉正在跑的会话。传了它之后，界面那一页可以随便关/刷新，
	// 主动停服只剩两条明路：托盘右键退出、Ctrl+C。
	Headless bool
	// Logf 是可选的日志出口（GUI 传自己的日志器）。
	//
	// 存在的理由：代理转发失败时，用户能看到的只有客户端里一句
	// 「502 | Trace Id」，原因全在服务端。没有这个出口，排查只能靠
	// 重新插桩——2026-09-27 那次"注入的模型一用就 502"正是如此。
	Logf func(format string, args ...any)

	// HostExe 是用户钉住的客户端主程序（设置文件里的 hostExe）。
	//
	// 存在的理由：国内版的凭据是加密信封，解开它要启动客户端主程序。
	// 用户钉了位置就必须用他钉的那个——否则会出现"界面读的是这份账号、
	// 解开的却是另一处安装的凭据"这种谁也看不出来的错配。
	HostExe string
}

// Server 是内嵌界面的本地服务端。
type Server struct {
	opts  Options
	token string

	ln   net.Listener
	http *http.Server

	mu         sync.Mutex
	lastActive time.Time

	// openConvMu 保护 openConv：客户端界面当前打开的会话 id。
	// 由注入守护经 CDP 从渲染进程读出来（inject.RunDaemon 的 onOpenConversation
	// → SetOpenConversation），面板的「当前对话」优先用它，读不到才退回
	// jsonl mtime 推断。只放内存。
	openConvMu sync.RWMutex
	openConv   string

	// cfgMu 串行化本进程内"读设置 → 改字段 → 写设置"这一整段。
	//
	// 为什么需要：设置文件是单份 JSON，几个写入口（提供方卡片、签到开关、
	// 回收站开关）都是 Load→改→Save 的读-改-写。两个请求并发时，后写的会用
	// 它读到的那份旧快照整体覆盖前者刚保存的字段——用户看到的是"刚存的卡片
	// 又把上一个设置改回去了"。config.Save 本身是原子的，但原子只保证"不写坏
	// 文件"，不保证"不丢更新"。
	//
	// 只在 webui 进程内加锁；跨进程（CLI 与界面同时改）不管——那种场景本来就
	// 该由用户避免，而引入文件锁的成本远大于收益。
	cfgMu sync.Mutex

	// proxyLog 是代理事件的环形缓冲（见 proxylog.go），proxyMu 保护它。
	proxyLog []ProxyLogEntry
	proxyMu  sync.Mutex

	// dataSyncMu 保证同一时间只跑一批数据导入同步（手动与定时器不打架）。
	dataSyncMu sync.Mutex

	// 记忆库：索引状态与后端操作（后端字段是测试接缝，零值/默认走 internal/memory）。
	memoryIndexMu      sync.Mutex
	memoryIndexing     bool
	memoryLastIndex    *memory.IndexResult
	memoryLastIndexErr string
	memoryStatsFn      func(*variant.Probe) (*memory.Stats, error)
	memoryIndexFn      func(*variant.Probe, bool) (*memory.IndexResult, error)
	memorySearchFn     func(*variant.Probe, memory.SearchQuery) (*memory.SearchResult, error)
	memoryReadFn       func(*variant.Probe, memory.ReadQuery) ([]memory.Event, error)

	// 账号赠送包逐张到期明细（所有账号额度页用），按 side:accountID 缓存。
	accountCardsMu    sync.Mutex
	accountCardsCache map[string]accountCardsEntry

	// accountLiveMu 保护 accountLiveCache：其他账号的实时模型清单缓存。
	accountLiveMu       sync.Mutex
	accountLiveCache    map[string]accountLiveEntry
	accountLiveInflight map[string]*accountLiveCall

	// rate 是代理观察到"每个模型此刻能不能用"（见 quotalive.go）。
	//
	// 它存在的理由是：客户端会话文件里的限流记录只增不减，答不了
	// "现在恢复了吗"；只有真正跟上游说话的代理知道。
	rate rateState

	// lastHold 记住上一次给出的新鲜 last（见 embedstats.LastHold）。
	//
	// 直连遥测只读会话日志尾部，新一轮生成中思考与工具输出会把上一轮的
	// 用量记录挤出窗口、新用量又未落盘，遥测一时返回 nil；此时若直接拿
	// nil 去融合，就会跌回几天前的网关记录、显示"空闲"。先拿上一次的
	// last 老化显示（fresh → aged → 满 120 分钟才空闲），任何更新的
	// 记录一到就替换它。只放内存，进程重启清空。
	lastHold *embedstats.LastHold[embedLastStats]

	// guardian 负责后台自适应遥测与活跃心跳守护，防服务端风控。
	guardian *telemetry.Guardian

	// growthGuardian 负责后台猫咪旅行自适应巡检、自动收割与每日任务扫荡。
	growthGuardian *growth.TravelGuardian

	done     chan struct{}
	doneOnce sync.Once

	// 以下三个是测试接缝：零值走真实实现（官方地址、读认证文件、丢弃日志）。
	// 不导出是因为它们只服务于测试与 CLI 接线，不是调用方该关心的旋钮。
	//
	// logFn 接上后代理事件由 note() 双写：一份进内存给界面看，一份落日志文件。
	logFn              func(format string, args ...any)
	upstreamBaseFn     func() string
	intlCredFn         func(*variant.Probe) (usage.ProxyCredentials, error)
	domesticCredFn     func(*variant.Probe) (credential.Credential, error)
	domesticEndpointFn func() string
	liveAccountsFn     func(*variant.Probe) map[string]*usage.LiveAccount
	// storeLiveAccountFn 覆盖“强制刷新后把主账号实时数据写回共享快照”
	// （面板额度段读的是 LiveAccountsCached，刷新后要同步）。
	storeLiveAccountFn func(variant.ID, *usage.LiveAccount)
	// accountLiveFn 覆盖“按账号拉取实时模型清单”（其他账号模型路由用）。
	accountLiveFn func(variant.ID, credential.Account, bool) (*usage.LiveAccount, error)
	// freeProbeFn 覆盖“用指定账号凭据测试单个免费模型连通性”。
	freeProbeFn func(string, variant.ID, credential.Credential, string) usage.FreeModelProbeResult
	// freeCardsForAccountFn 覆盖“按账号拉逐张赠送卡到期明细”。测试必须打桩，
	// 否则会拿假 token 去打真实后端。
	freeCardsForAccountFn func(variant.ID, credential.Account, []string) ([]usage.FreeCard, error)
	// freeCardsFn 覆盖“面板额度段按侧读逐张赠送卡”。零值走 usage.FreeCardsFor
	// + 60 秒缓存；测试打桩，避免拿假探针打真接口。
	freeCardsFn          func(side string, codes []string) []usage.FreeCard
	chatRefreshAccountFn func(context.Context, *http.Client, *variant.Probe, variant.ID, string) (*credential.Account, error)
	// logPathFn 覆盖"日志文件在哪"。quotalive.go 启动时会从日志尾部恢复
	// 限流状态（进程重启后内存里那份就没了，而模型可能还被限着）。
	logPathFn func() string
	// checkinDepsFn 覆盖签到的依赖（接口地址与凭据）。
	//
	// 没有这个接缝，唯一能验证这条链路的办法就是拿**真账号去签一次**——
	// 那是个写操作，不能出现在测试里。
	checkinDepsFn func() checkin.Deps
	// terminateClientFn 覆盖"关闭一侧客户端"。零值按进程名真杀。
	// 测试必须给假实现：客户端宿主就是 wbmux.exe 本身，整包测试真跑
	// 一次会把本机正在用的实例关掉（2026-11-22 实测被带走）。
	terminateClientFn func(exe string) (int, error)
	// latestSessionFn 覆盖"最近一次会话用量"（面板双源融合用）。
	// 没有它，面板的网关/直连判定只能拿真实会话文件撞，测不了。
	latestSessionFn func() *sessiontelemetry.SessionMetric
	// dataDirFn 覆盖"客户端数据目录"。零值按 probe 解析（国内档位）。
	// 存储清理的测试必须指到临时目录，否则会去扫真实的 ~/.workbuddy。
	dataDirFn func() string

	// 网关模式（POST /v1/messages）的三个测试接缝：零值走环境变量
	// WBMUX_GATEWAY_UPSTREAM / WBMUX_GATEWAY_API_KEY / WBMUX_GATEWAY_BEARER。
	gatewayUpstreamFn func() string
	gatewayAPIKeyFn   func() string
	gatewayBearerFn   func() bool
}

// upstreamBase 返回国际后端地址。测试要能指到本地假上游，
// 否则唯一能验证转发逻辑的办法就是真打一次官方接口。
func (s *Server) upstreamBase() string {
	if s.upstreamBaseFn != nil {
		return s.upstreamBaseFn()
	}
	return usage.IntlEndpoint()
}

// intlCred 读国际侧凭据。同样是测试接缝：假安装环境里没有认证文件。
func (s *Server) intlCred(p *variant.Probe) (usage.ProxyCredentials, error) {
	if s.intlCredFn != nil {
		return s.intlCredFn(p)
	}
	return usage.IntlProxyCredentials(p)
}

// updateConfig 在锁内完成"读设置 → 交给 fn 改 → 写回"。
//
// 所有会改设置的入口都该走这里，避免并发读-改-写互相覆盖（见 cfgMu 注释）。
// fn 返回错误时不写盘，设置保持原样。
func (s *Server) updateConfig(fn func(*config.Config) error) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := fn(&cfg); err != nil {
		return err
	}
	return config.Save(cfg)
}

// New 构造服务端，但尚未开始监听。
func New(opts Options) (*Server, error) {
	token := opts.Token
	if token == "" {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return nil, fmt.Errorf("生成访问令牌失败: %w", err)
		}
		token = hex.EncodeToString(buf[:])
	}
	p := opts.Probe
	if p == nil {
		p = variant.DefaultProbe()
	}
	srv := &Server{
		opts:       opts,
		token:      token,
		lastActive: time.Now(),
		done:       make(chan struct{}),
		logFn:      opts.Logf,
		lastHold:   embedstats.NewLastHold[embedLastStats](),
	}
	srv.memoryStatsFn = memory.GetStats
	srv.memoryIndexFn = func(p *variant.Probe, full bool) (*memory.IndexResult, error) {
		return memory.Index(p, memory.IndexOptions{Full: full})
	}
	srv.memorySearchFn = memory.Search
	srv.memoryReadFn = memory.Read
	srv.guardian = telemetry.NewGuardian(
		p.Home,
		p.GOOS,
		srv.upstreamBase(),
		func() (string, string, error) {
			c, err := srv.intlCred(srv.probe())
			if err != nil {
				return "", "", err
			}
			return c.Token, c.UID, nil
		},
	)
	srv.guardian.SetTokenRefresher(func(ctx context.Context) (bool, error) {
		refreshed, didRefresh, err := credential.RefreshActiveIfNeeded(ctx, probeHTTPClient(), srv.probe(), variant.Intl, 2*time.Hour)
		if didRefresh && refreshed != nil {
			srv.note(ProxyLogEntry{
				Level: "info",
				Text:  fmt.Sprintf("遥测守护已自动为活跃账号静默保鲜续期：%s (%s)", refreshed.Nickname, refreshed.UID),
			})
			usage.InvalidateLiveCache(variant.Intl)
		}
		return didRefresh, err
	})
	srv.growthGuardian = growth.NewTravelGuardian(growth.GuardianConfig{
		Endpoint: srv.domesticEndpoint(),
		CredGetter: func() (credential.Credential, error) {
			return srv.domesticCred(srv.probe())
		},
		AccountsGetter: func() []growth.GuardianAccount {
			p := srv.probe()
			list, err := credential.ListAccounts(p, variant.CN)
			if err != nil {
				return nil
			}
			out := make([]growth.GuardianAccount, 0, len(list))
			for _, acc := range list {
				if strings.TrimSpace(acc.Token) == "" {
					continue
				}
				// 临期时顺带无感刷新；失败则沿用原凭据。
				if fresh, _, ferr := credential.EnsureFreshAccount(context.Background(), probeHTTPClient(), p, variant.CN, acc.ID, 5*time.Minute); ferr == nil && strings.TrimSpace(fresh.Token) != "" {
					acc = fresh
				}
				out = append(out, growth.GuardianAccount{
					ID:   acc.ID,
					Name: nonEmpty(acc.Nickname, acc.UID, acc.ID),
					Cred: credential.CredentialOfAccount(acc),
				})
			}
			// 账号库为空或未迁移时退回旧通道（当前活跃账号）。
			if len(out) == 0 {
				if c, cerr := srv.domesticCred(p); cerr == nil && strings.TrimSpace(c.Token) != "" {
					out = append(out, growth.GuardianAccount{
						ID:   "default",
						Name: nonEmpty(c.Nickname, "当前账号"),
						Cred: c,
					})
				}
			}
			return out
		},
		OnNote: func(level, text string) {
			srv.note(ProxyLogEntry{
				Level: level,
				Text:  text,
			})
		},
		AutoDailySweep: true,
	})
	return srv, nil
}

// Start 开始监听。
//
// 令牌会写进访问地址的查询串，界面用它作为后续 API 调用的凭据。
// 这样做的原因是防"本地 CSRF"：任何网页都能向 127.0.0.1 发请求，
// 但没有令牌就调不动接口。令牌是每次启动随机生成的，外部猜不到。
func (s *Server) Start() error {
	addr := s.opts.Addr
	var ln net.Listener
	var err error
	if addr == "" {
		// 首选默认固定端口 35907：稳定持久，国内客户端 models.json 跨次不失效
		ln, err = net.Listen("tcp", DefaultAddr)
		if err != nil {
			// 默认固定端口已被占用，退回系统随机可用端口
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
	} else {
		ln, err = net.Listen("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("无法监听 %s: %w", addr, err)
	}
	s.ln = ln

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/sessions", s.handleSessionsPage)
	mux.HandleFunc("/embed", s.handleEmbedPage)
	mux.HandleFunc("/api/state", s.guard(s.handleState))
	mux.HandleFunc("/api/embed/stats", s.guard(s.handleEmbedStats))
	mux.HandleFunc("/api/clients/status", s.guard(s.handleClientsStatus))
	mux.HandleFunc("/api/doctor", s.guard(s.handleDoctor))
	mux.HandleFunc("/api/preview", s.guard(s.handlePreview))
	mux.HandleFunc("/api/launch", s.guard(s.handleLaunch))
	mux.HandleFunc("/api/restart-client", s.guard(s.handleRestart))
	mux.HandleFunc("/api/terminate-client", s.guard(s.handleTerminateClient))
	mux.HandleFunc("/api/launch-both", s.guard(s.handleLaunchBoth))
	mux.HandleFunc("/api/probe", s.guard(s.handleProbe))
	mux.HandleFunc("/api/inject-custom-models", s.guard(s.handleInjectCustomModels))
	mux.HandleFunc("/api/inject-cn-into-intl", s.guard(s.handleInjectCNIntoIntl))
	mux.HandleFunc("/api/client/inject-cn-into-intl", s.guard(s.handleInjectCNIntoIntl))
	mux.HandleFunc("/api/custom-models/intl-selection", s.guard(s.handleIntlModelSelection))
	mux.HandleFunc("/api/custom-models/cn-selection", s.guard(s.handleCNModelSelection))
	mux.HandleFunc("/api/providers", s.guard(s.handleProviders))
	// 数据导入：Excel/CSV → SQLite 定时增量，给 BI 看板供数。
	mux.HandleFunc("/api/data/jobs", s.guard(s.handleDataJobs))
	mux.HandleFunc("/api/data/jobs/update", s.guard(s.handleDataJobUpdate))
	mux.HandleFunc("/api/data/jobs/remove", s.guard(s.handleDataJobRemove))
	mux.HandleFunc("/api/data/sync", s.guard(s.handleDataSync))
	// 记忆库：本机会话原始日志 → SQLite+FTS5，界面索引与检索。
	mux.HandleFunc("/api/memory/stats", s.guard(s.handleMemoryStats))
	mux.HandleFunc("/api/memory/index", s.guard(s.handleMemoryIndex))
	mux.HandleFunc("/api/memory/search", s.guard(s.handleMemorySearch))
	mux.HandleFunc("/api/memory/read", s.guard(s.handleMemoryRead))
	mux.HandleFunc("/api/providers/import/cc-switch/preview", s.guard(s.handleCCSwitchPreview))
	mux.HandleFunc("/api/providers/import/cc-switch/apply", s.guard(s.handleCCSwitchApply))
	mux.HandleFunc("/api/providers/export/cc-switch/preview", s.guard(s.handleCCSwitchExportPreview))
	mux.HandleFunc("/api/providers/export/cc-switch/apply", s.guard(s.handleCCSwitchExportApply))
	mux.HandleFunc("/api/ccswitch/export/preview", s.guard(s.handleCCSwitchExportPreview))
	mux.HandleFunc("/api/ccswitch/export/apply", s.guard(s.handleCCSwitchExportApply))
	mux.HandleFunc("/api/proxy-log", s.guard(s.handleProxyLog))
	mux.HandleFunc("/api/zcode/list", s.guard(s.handleZCodeList))
	mux.HandleFunc("/api/zcode/show", s.guard(s.handleZCodeShow))
	mux.HandleFunc("/api/zcode/export", s.guard(s.handleZCodeExport))
	mux.HandleFunc("/api/zcode/delete", s.guard(s.handleZCodeDelete))
	mux.HandleFunc("/api/zimport", s.guard(s.handleZImport))
	s.registerOpenAI(mux)
	mux.HandleFunc("/api/migrate/survey", s.guard(s.handleMigrateSurvey))
	mux.HandleFunc("/api/migrate/apply", s.guard(s.handleMigrateApply))
	mux.HandleFunc("/api/quit", s.guard(s.handleQuit))
	mux.HandleFunc("/api/ping", s.guard(s.handlePing))
	mux.HandleFunc("/api/events", s.guard(s.handleEvents))
	mux.HandleFunc("/api/update/check", s.guard(s.handleUpdateCheck))
	mux.HandleFunc("/api/update/target-info", s.guard(s.handleUpdateTargetInfo))
	mux.HandleFunc("/api/update/apply-stream", s.guard(s.handleUpdateApplyStream))
	mux.HandleFunc("/api/open-folder", s.guard(s.handleOpenFolder))
	mux.HandleFunc("/api/open-url", s.guard(s.handleOpenURL))
	mux.HandleFunc("/api/update/apply", s.guard(s.handleUpdateApply))
	// 安装包解包与版本对比：只读客户端安装目录，解包产物进缓存目录。
	mux.HandleFunc("/api/update/inspect", s.guard(s.handleUpdateInspect))
	mux.HandleFunc("/api/update/diff", s.guard(s.handleUpdateDiff))
	mux.HandleFunc("/api/update/unpack", s.guard(s.handleUpdateUnpack))
	mux.HandleFunc("/api/gateway/stats", s.guard(s.handleGatewayStats))
	mux.HandleFunc("/api/gateway/clear", s.guard(s.handleGatewayClear))
	mux.HandleFunc("/api/gateway/export", s.guard(s.handleGatewayExport))
	mux.HandleFunc("/api/model-radar/status", s.guard(s.handleModelRadarStatus))
	mux.HandleFunc("/api/model-radar/ping", s.guard(s.handleModelRadarPing))
	mux.HandleFunc("/api/shortcut", s.guard(s.handleShortcut))
	mux.HandleFunc("/api/usage", s.guard(s.handleUsage))
	mux.HandleFunc("/api/usage/history", s.guard(s.handleUsageHistory))
	mux.HandleFunc("/api/sessions", s.guard(s.handleSessionsAPI))
	mux.HandleFunc("/api/sessions/clean", s.guard(s.handleSessionsClean))
	mux.HandleFunc("/api/sessions/clean/rows", s.guard(s.handleSessionsCleanRows))
	mux.HandleFunc("/api/sessions/clean/pick", s.guard(s.handleSessionsPickClean))
	mux.HandleFunc("/api/sessions/handoff", s.guard(s.handleSessionsHandoff))
	mux.HandleFunc("/api/embed/handoffs", s.guard(s.handleEmbedHandoffs))
	mux.HandleFunc("/api/embed/handoff", s.guard(s.handleEmbedHandoff))
	mux.HandleFunc("/api/embed/handoff/delete", s.guard(s.handleEmbedHandoffDelete))
	mux.HandleFunc("/api/embed/handoff/clean", s.guard(s.handleEmbedHandoffClean))
	mux.HandleFunc("/api/embed/current", s.guard(s.handleEmbedCurrent))
	mux.HandleFunc("/api/sessions/export", s.guard(s.handleSessionsExport))
	// 存储清理：盘点与"缓存类"回收，与 /api/sessions/* 分开——
	// 那边动的是对话本身（不可逆），这边只动备份/日志（进回收站）。
	mux.HandleFunc("/api/storage/audit", s.guard(s.handleStorageAudit))
	mux.HandleFunc("/api/storage/sessions", s.guard(s.handleStorageSessions))
	mux.HandleFunc("/api/storage/others", s.guard(s.handleStorageOthers))
	mux.HandleFunc("/api/storage/projects", s.guard(s.handleStorageProjects))
	mux.HandleFunc("/api/storage/prune", s.guard(s.handleStoragePrune))
	mux.HandleFunc("/api/storage/exclude", s.guard(s.handleStorageExclude))
	// 沙箱审计日志：logs/sandbox/<YYYYMMDD>。单独两个入口而不是塞进 audit/prune——
	// 它的判据是"整天"、执行是永久删除，与上面"逐文件进回收站"的语义不同。
	mux.HandleFunc("/api/storage/sandbox", s.guard(s.handleStorageSandbox))
	mux.HandleFunc("/api/storage/sandbox/prune", s.guard(s.handleStorageSandboxPrune))
	// 整页路由：不走 guard（失败要回 HTML 而不是 JSON），自己校验令牌。
	mux.HandleFunc("/session", s.handleSessionView)
	mux.HandleFunc("/api/recycle/scan", s.guard(s.handleRecycleScan))
	mux.HandleFunc("/api/recycle/clean", s.guard(s.handleRecycleClean))
	mux.HandleFunc("/api/recycle/auto", s.guard(s.handleRecycleAuto))
	mux.HandleFunc("/api/compact", s.guard(s.handleCompactSetting))
	mux.HandleFunc("/api/checkin", s.guard(s.handleCheckin))
	mux.HandleFunc("/api/checkin/claim", s.guard(s.handleCheckinClaim))
	mux.HandleFunc("/api/checkin/auto", s.guard(s.handleCheckinAuto))
	mux.HandleFunc("/api/checkin/auto-toggle", s.guard(s.handleAutoCheckinToggle))
	mux.HandleFunc("/api/checkin/accounts", s.guard(s.handleCheckinAccounts))
	mux.HandleFunc("/api/checkin/accounts/claim", s.guard(s.handleCheckinAccountsClaim))
	mux.HandleFunc("/api/checkin/accounts/auto", s.guard(s.handleCheckinAccountsAuto))
	mux.HandleFunc("/api/client-update", s.guard(s.handleClientUpdatePolicy))
	mux.HandleFunc("/api/chat-proxy-toggle", s.guard(s.handleChatProxyToggle))
	mux.HandleFunc("/api/failover-switch-toggle", s.guard(s.handleFailoverSwitchToggle))
	mux.HandleFunc("/api/search/debug", s.guard(s.handleSearchDebug))
	mux.HandleFunc("/api/workspace", s.guard(s.handleWorkspace))
	mux.HandleFunc("/api/workspace/plan", s.guard(s.handleWorkspacePlan))
	mux.HandleFunc("/api/workspace/apply", s.guard(s.handleWorkspaceApply))
	mux.HandleFunc("/api/workspace/move-session", s.guard(s.handleWorkspaceMoveSession))
	mux.HandleFunc("/api/telemetry", s.guard(s.handleTelemetry))
	mux.HandleFunc("/api/credentials/import", s.guard(s.handleCredentialImport))
	mux.HandleFunc("/api/credentials/export", s.guard(s.handleCredentialExport))
	mux.HandleFunc("/api/accounts/list", s.guard(s.handleAccountsList))
	mux.HandleFunc("/api/accounts/switch", s.guard(s.handleAccountSwitch))
	mux.HandleFunc("/api/accounts/delete", s.guard(s.handleAccountDelete))
	mux.HandleFunc("/api/accounts/refresh", s.guard(s.handleAccountRefresh))
	mux.HandleFunc("/api/accounts/models", s.guard(s.handleAccountModels))
	mux.HandleFunc("/api/accounts/model-selection", s.guard(s.handleAccountModelSelection))
	mux.HandleFunc("/api/accounts/quota", s.guard(s.handleAccountsQuota))
	mux.HandleFunc("/api/accounts/probe-free", s.guard(s.handleAccountsProbeFree))
	mux.HandleFunc("/api/auth/start", s.guard(s.handleAuthStart))
	mux.HandleFunc("/api/auth/poll", s.guard(s.handleAuthPoll))
	mux.HandleFunc("/api/auth/web-login", s.guard(s.handleAuthWebLogin))
	mux.HandleFunc("/api/growth/streak", s.guard(s.handleGrowthStreak))
	mux.HandleFunc("/api/growth/redeem", s.guard(s.handleGrowthRedeem))
	mux.HandleFunc("/api/growth/intl/simulate-active", s.guard(s.handleGrowthIntlSimulateActive))
	mux.HandleFunc("/api/growth/intl/accounts", s.guard(s.handleIntlActivityAccounts))
	mux.HandleFunc("/api/growth/intl/accounts/simulate-active", s.guard(s.handleIntlActivitySimulate))
	mux.HandleFunc("/api/intl/simulate-active", s.guard(s.handleGrowthIntlSimulateActive))
	mux.HandleFunc("/api/growth/domestic/tasks", s.guard(s.handleGrowthDomesticTasks))
	mux.HandleFunc("/api/growth/domestic/accounts", s.guard(s.handleGrowthDomesticAccounts))
	mux.HandleFunc("/api/growth/domestic/accounts/claim-all", s.guard(s.handleGrowthDomesticAccountsClaimAll))
	mux.HandleFunc("/api/growth/domestic/accounts/sweep", s.guard(s.handleGrowthDomesticAccountsSweep))
	mux.HandleFunc("/api/growth/domestic/run", s.guard(s.handleGrowthDomesticRun))
	mux.HandleFunc("/api/growth/domestic/claim", s.guard(s.handleGrowthDomesticClaim))
	mux.HandleFunc("/api/growth/domestic/claim-all", s.guard(s.handleGrowthDomesticClaimAll))
	mux.HandleFunc("/api/growth/domestic/sweep", s.guard(s.handleGrowthDomesticSweep))
	mux.HandleFunc("/api/growth/domestic/compensation", s.guard(s.handleGrowthDomesticCompensation))
	mux.HandleFunc("/api/growth/domestic/compensation/claim", s.guard(s.handleGrowthDomesticCompensationClaim))
	mux.HandleFunc("/api/growth/domestic/buddy", s.guard(s.handleGrowthDomesticBuddy))
	mux.HandleFunc("/api/growth/domestic/buddy/open", s.guard(s.handleGrowthDomesticBuddyOpen))
	mux.HandleFunc("/api/growth/domestic/buddy/travel", s.guard(s.handleGrowthDomesticBuddyTravel))
	mux.HandleFunc("/api/growth/domestic/guardian", s.guard(s.handleGrowthDomesticGuardian))
	mux.HandleFunc("/api/growth/domestic/guardian/trigger", s.guard(s.handleGrowthDomesticGuardianTrigger))
	mux.HandleFunc("/api/search/test", s.guard(s.handleSearchDebug))

	s.http = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = s.http.Serve(ln) }()
	go s.watchIdle()
	go s.startTelemetryGuardian()
	go s.startGrowthGuardian()
	// 排除规则守护：客户端每次会话启动都会用内置默认值重写
	// excluded_backup_roots.json，我们追加的规则会被抹掉，靠低频巡检补回来。
	go s.startExclusionGuard()
	// 数据导入定时任务：只在界面常驻期间跑，按各任务的 --every 到点同步。
	go s.startDataScheduler()
	s.resumeAutoClean()
	s.applyAutoUpdatePolicy()
	return nil
}

// applyAutoUpdatePolicy 压住客户端的"启动时静默自动更新"。
//
// 详见 internal/autoupdate 的包注释。一句话：客户端 5.8.3 的
// `early-silent-startup-update`（窗口出现**之前**就跑、会直接静默装）读的是
// `<数据目录>/app/app-config.json` 里的 userSetting —— **不是**我们
// 2026-10-04 写的 settings.json。那个键的优先级最高，写上就等于把这条链路压住。
//
// 为什么值得做：wbmux 靠客户端未公开的配置行为工作，"客户端被悄悄升到新版本"
// 恰恰是机制失效的主要来源。2026-10-15 那次升级就把 models.json 的格式改了，
// 注入的模型集体读不到、上下文回落到 300k。
//
// 可选功能（默认关，仅在用户显式开启时压制）；未开启时不主动触碰客户端配置。
func (s *Server) applyAutoUpdatePolicy() {
	cfg, err := config.Load()
	if err != nil || !config.DisableAutoUpdateOn(cfg) {
		return
	}
	res := s.applyClientUpdatePolicy(true, cfg.CustomClientAppConfigPath)
	if res.ModifiedCount > 0 {
		s.logf("已按用户配置关闭客户端的启动静默自动更新（改动了 %d 处；下次启动客户端生效）", res.ModifiedCount)
	}
}

// touch 记录一次活动，供空闲判定使用。
func (s *Server) touch() {
	s.mu.Lock()
	s.lastActive = time.Now()
	s.mu.Unlock()
}

// watchIdle 在长时间无人访问后关闭服务。
func (s *Server) watchIdle() {
	d := s.opts.IdleTimeout
	if d <= 0 {
		return
	}
	// 检查间隔取超时的四分之一，保证判定误差不超过 25%。
	// 下限只影响测试里的小取值（真实取值如 30m 对应 7.5m），
	// 设成 100ms 是为了让超时相关的用例不必等上好几秒。
	tick := d / 4
	if tick < 100*time.Millisecond {
		tick = 100 * time.Millisecond
	}
	t := time.NewTicker(tick)
	defer t.Stop()

	for {
		select {
		case <-s.done:
			return
		case <-t.C:
			s.mu.Lock()
			idle := time.Since(s.lastActive)
			s.mu.Unlock()
			if idle >= d {
				s.Shutdown()
				return
			}
		}
	}
}

// URL 返回带令牌的访问地址。
func (s *Server) URL() string {
	return fmt.Sprintf("http://%s/?t=%s", s.ln.Addr().String(), s.token)
}

// Addr 返回实际监听的地址。
func (s *Server) Addr() string {
	if s.ln == nil {
		if s.opts.Addr != "" {
			return s.opts.Addr
		}
		return DefaultAddr
	}
	return s.ln.Addr().String()
}

// Token 返回本次使用的访问令牌。调用方（CLI）需要把它存下来，
// 好让下次启动沿用同一个——令牌变了，注入到国内客户端的模型就失效了
// （见 config.GUIToken 的注释）。
func (s *Server) Token() string { return s.token }

// Done 在界面请求关闭（或空闲超时）后关闭，供调用方阻塞等待。
//
// 返回通道而不是阻塞式方法：调用方通常还要同时等 Ctrl+C，
// 用 select 组合两个来源比开一个 goroutine 转发干净。
func (s *Server) Done() <-chan struct{} { return s.done }

// Shutdown 停止服务。
func (s *Server) Shutdown() {
	// 先停后台循环：服务没了之后它不该还在扫盘清理回收站。
	stopAutoClean()
	s.doneOnce.Do(func() {
		close(s.done)
		if s.http != nil {
			_ = s.http.Close()
		}
	})
}

// Headless 报告当前是否"只当转发服务用"（界面请求关闭不退出进程）。
func (s *Server) Headless() bool { return s.opts.Headless }

// guard 校验令牌。
// checkToken 校验请求带没带对的令牌（头或查询串都认）。
//
// 抽出来是因为**页面**也要用它：会话查看页是整页 HTML，不走 guard
// （guard 失败会回 JSON），但同样必须挡住无令牌的访问
// ——那个页面里内嵌着会话正文。
func (s *Server) checkToken(r *http.Request) bool {
	got := r.Header.Get("X-Wbmux-Token")
	if got == "" {
		got = r.URL.Query().Get("t")
	}
	// 定长比较，避免按字节提前返回泄漏信息。
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

func (s *Server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.touch()
		if !s.checkToken(r) {
			writeErr(w, http.StatusForbidden, "令牌无效")
			return
		}
		next(w, r)
	}
}

// handleEvents 是页面生命周期的事件流（SSE）。
//
// 为什么需要它：托盘退出/关闭界面只结束本地服务进程，界面窗口是浏览器
// 开的，进程管不到它——窗口会一直挂着，用户只能手动关（2026-09-28 反馈
// "托盘按退出了，这个还开着"）。有了这条长连，服务端一退连接立刻断开，
// 前端收到就自己 window.close()（--app 模式的窗口允许脚本自关；普通
// 标签页浏览器不让关，前端有自己的提示页兜底）。
//
// 注意 Shutdown 用的是 http.Close（直接掐断活动连接，见 Shutdown 注释），
// 所以下面这层循环不需要优雅收尾——连接被掐，前端 onerror 立刻触发。
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "当前连接不支持事件流")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	// retry 告诉浏览器断线后 2 秒重连；前端的重连判定窗口（3.5 秒）
	// 以它为准。先发一行注释让 onopen 尽早就绪。
	fmt.Fprint(w, "retry: 2000\n\n: hello\n\n")
	fl.Flush()
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case <-s.done:
			fmt.Fprint(w, "event: bye\ndata: {}\n\n")
			fl.Flush()
			return
		}
	}
}

// handlePing 是页面的心跳，只为把服务端的空闲计时顶掉。
//
// 单独一个接口而不是复用 /api/state：心跳每秒都在跑，不该顺带触发
// 一遍安装探测（那要读注册表、扫目录）。
func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.touch()
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	// 首页也要令牌：否则任何网页都能把它嵌进 iframe 里诱导点击。
	got := r.URL.Query().Get("t")
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("令牌无效。请通过 `wbmux gui` 重新打开界面。\n"))
		return
	}

	page, err := RenderIndexPage()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "界面资源组装失败: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(page)
}

// ---------- 数据形状 ----------
//
// 这些结构是界面与后端之间的契约。刻意与内部类型分开：内部类型
// （variant.Install 等）字段没有 JSON 标签，直接暴露会让界面耦合到实现细节。

// InstallView 是一套安装的探测结果。
type InstallView struct {
	ID          variant.ID `json:"id"`
	DisplayName string     `json:"displayName"`
	Found       bool       `json:"found"`
	Executable  string     `json:"executable"`
	Source      string     `json:"source"`
	Version     string     `json:"version"`
	Build       string     `json:"build"`
	DataDir     string     `json:"dataDir"`
	Problems    []string   `json:"problems"`
	Running     bool       `json:"running"`
	PIDs        []int      `json:"pids,omitempty"`
}

// ClientProcessStatus 记录单侧客户端实时进程状态。
type ClientProcessStatus struct {
	Running bool  `json:"running"`
	PIDs    []int `json:"pids,omitempty"`
}

// BackendView 是一套后端。
type BackendView struct {
	ID             variant.ID `json:"id"`
	DisplayName    string     `json:"displayName"`
	Endpoint       string     `json:"endpoint"`
	DataFolderName string     `json:"dataFolderName"`
	// Installed 表示该档位自己的安装是否在本机存在。
	Installed bool `json:"installed"`
	// IsHost 表示当前会不会拿它当宿主程序。
	IsHost bool `json:"isHost"`
}

// SettingsView 是设置文件的摘要。
type SettingsView struct {
	Path              string   `json:"path"`
	HostVariant       string   `json:"hostVariant"`
	HostExe           string   `json:"hostExe"`
	ExtraEndpoints    []string `json:"extraEndpoints"`
	ProxyChatRequests bool     `json:"proxyChatRequests"`
	ChatProxyAddr     string   `json:"chatProxyAddr"`
	ProxyDescribe     string   `json:"proxyDescribe"`
	DetectedProxyAddr string   `json:"detectedProxyAddr"`
	// FailoverSwitchActive 为真：429/402 故障转移时自动切换并写盘 active 主账号（A 模式）；
	// 为假（默认）：只对本次请求换号，不改主账号（B 模式）。
	FailoverSwitchActive bool `json:"failoverSwitchActive"`
}

// State 是界面首屏所需的全部数据。
type State struct {
	Version  string          `json:"version"`
	Installs []InstallView   `json:"installs"`
	Backends []BackendView   `json:"backends"`
	Settings SettingsView    `json:"settings"`
	HostID   variant.ID      `json:"hostId"`
	HostNote string          `json:"hostNote"`
	CanRun   map[string]bool `json:"canRun"`
	// Quota 是当前被限流的模型。界面据此在**顶部**提醒，见下面理由。
	Quota []ProxyQuota `json:"quota,omitempty"`
	// QuotaWarn 是把限流的后果说清楚的一句话。
	//
	// 为什么要在首屏喊一嗓子：客户端拿到 429 之后会**自己换模型**继续跑，
	// 而国内客户端那边的备选往往是**付费**模型。用户看不到这个切换，
	// 等发现时已经在烧钱了。wbmux 拦不住客户端的故障转移（那条路不经过
	// 代理），能做的就是把它说破。
	QuotaWarn string `json:"quotaWarn,omitempty"`
	// SelectedIntlModels 是用户选中的国际端付费/高级模型 ID 列表。
	SelectedIntlModels []string `json:"selectedIntlModels,omitempty"`
	// SelectedCNModels 是用户选中的国内专属模型 ID 列表（反向注入国际版客户端）。
	SelectedCNModels []string `json:"selectedCNModels"`
	// CuratedCNModels 是国内默认精选推荐模型 ID 列表。
	CuratedCNModels []string `json:"curatedCNModels,omitempty"`
	// Clients 记录国内端与国际端客户端进程实时运行感知。
	Clients map[string]ClientProcessStatus `json:"clients,omitempty"`
}

// CheckView 是 doctor 的单项结论。
type CheckView struct {
	Name   string `json:"name"`
	Level  string `json:"level"`
	Detail string `json:"detail"`
	Hint   string `json:"hint"`
}

// DoctorView 是 doctor 的完整结论。
type DoctorView struct {
	Passed  bool        `json:"passed"`
	Checks  []CheckView `json:"checks"`
	Summary string      `json:"summary"`
}

// PreviewView 是一次切换的预览。
type PreviewView struct {
	TargetID    variant.ID `json:"targetId"`
	TargetName  string     `json:"targetName"`
	TargetURL   string     `json:"targetUrl"`
	HostID      variant.ID `json:"hostId"`
	HostName    string     `json:"hostName"`
	Executable  string     `json:"executable"`
	ConfigPath  string     `json:"configPath"`
	DataDir     string     `json:"dataDir"`
	CommandLine string     `json:"commandLine"`
	Changes     []string   `json:"changes"`
	Warnings    []string   `json:"warnings"`
	Native      bool       `json:"native"`
	Launched    bool       `json:"launched"`
	// Restarted 说明这次是"先关掉旧的再启动"，而不是直接启动。
	// 界面据此换一句提示语——用户点的是重启按钮，回话不该说"已启动"。
	Restarted bool `json:"restarted,omitempty"`
	// Killed 是这次关掉了几个旧进程。0 表示本来就没在跑。
	// 报出来是为了让用户知道"它确实处理了旧的"，而不是跳过了一步。
	Killed int `json:"killed,omitempty"`
}

// ---------- 处理函数 ----------

func (s *Server) probe() *variant.Probe {
	if s.opts.Probe != nil {
		return s.opts.Probe
	}
	return variant.DefaultProbe()
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	probe := s.probe()

	cfg, err := config.Load()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cfgPath, _ := config.Path()

	st := State{
		Version: s.opts.Version,
		CanRun:  map[string]bool{},
		Quota:   s.quotaSnapshot(),
		Settings: SettingsView{
			Path:                 cfgPath,
			HostVariant:          cfg.HostVariant,
			HostExe:              cfg.HostExe,
			ProxyChatRequests:    config.ProxyChatRequestsOn(cfg),
			ChatProxyAddr:        cfg.ChatProxyAddr,
			ProxyDescribe:        netroute.Describe(),
			DetectedProxyAddr:    netroute.DetectedProxy(),
			FailoverSwitchActive: config.FailoverSwitchActiveOn(cfg),
		},
		SelectedIntlModels: cfg.SelectedIntlModels,
		SelectedCNModels:   cfg.SelectedCNModels,
		CuratedCNModels:    config.DefaultCuratedCNModels,
	}
	if len(st.Quota) > 0 {
		st.QuotaWarn = quotaWarnText(st.Quota)
	}

	// 逐档位探测安装与实时进程。
	found := map[variant.ID]bool{}
	st.Clients = make(map[string]ClientProcessStatus)
	for _, b := range variant.All() {
		procStat := clientproc.Inspect(b.WinExecutableName)
		st.Clients[string(b.ID)] = ClientProcessStatus{
			Running: procStat.Running,
			PIDs:    procStat.PIDs,
		}
	}

	for _, b := range variant.All() {
		inst := probe.Detect(b.ID, "")
		found[b.ID] = inst.Found
		procStat := st.Clients[string(b.ID)]
		st.Installs = append(st.Installs, InstallView{
			ID:          b.ID,
			DisplayName: b.DisplayName,
			Found:       inst.Found,
			Executable:  inst.Executable,
			Source:      inst.Source,
			Version:     inst.Version,
			Build:       shortBuild(inst.Build),
			DataDir:     inst.DataDir,
			Problems:    inst.Problems,
			Running:     procStat.Running,
			PIDs:        procStat.PIDs,
		})
	}

	// 宿主解析失败不算致命：界面仍要能显示"为什么不能启动"。
	hostID, _, hostErr := variant.Resolve(probe, cfg.HostVariant, cfg.HostExe)
	if hostErr != nil {
		st.HostNote = hostErr.Error()
	} else {
		st.HostID = hostID
	}

	for _, b := range variant.All() {
		st.Backends = append(st.Backends, BackendView{
			ID:             b.ID,
			DisplayName:    b.DisplayName,
			Endpoint:       b.Endpoint,
			DataFolderName: b.DataFolderName,
			Installed:      found[b.ID],
			IsHost:         b.ID == hostID,
		})
		// 只要宿主可用，两个后端都能连（覆盖模式不要求目标档位有安装）。
		st.CanRun[string(b.ID)] = hostErr == nil
	}

	writeJSON(w, st)
}

func (s *Server) handleClientsStatus(w http.ResponseWriter, r *http.Request) {
	out := make(map[string]ClientProcessStatus)
	for _, b := range variant.All() {
		procStat := clientproc.Inspect(b.WinExecutableName)
		out[string(b.ID)] = ClientProcessStatus{
			Running: procStat.Running,
			PIDs:    procStat.PIDs,
		}
	}
	writeJSON(w, map[string]any{"clients": out})
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	target, err := variant.Parse(r.URL.Query().Get("target"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "目标后端无效")
		return
	}
	cacheDir, err := config.CacheDir()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	rep := doctor.Run(doctor.Options{
		Target:   target,
		CacheDir: cacheDir,
		Probe:    s.probe(),
	})

	view := DoctorView{Passed: !rep.Failed()}
	for _, c := range rep.Checks {
		view.Checks = append(view.Checks, CheckView{
			Name: c.Name, Level: c.Level.String(), Detail: c.Detail, Hint: c.Hint,
		})
	}
	switch {
	case rep.Failed():
		view.Summary = "存在阻断性问题，当前配置下无法可靠切换后端。"
	case rep.Warnings() > 0:
		view.Summary = fmt.Sprintf("有 %d 项提示，功能可用但值得留意。", rep.Warnings())
	default:
		view.Summary = "全部通过。"
	}
	writeJSON(w, view)
}

// previewRequest 是 /api/preview 与 /api/launch 的请求体。
type previewRequest struct {
	Target variant.ID `json:"target"`
	Native bool       `json:"native"`
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	req, ok := s.decodeRequest(w, r)
	if !ok {
		return
	}
	view, err := s.buildPreview(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, view)
}

// 客户端进程管控（effectiveParentEnv, handleLaunch, handleRestart, handleLaunchBoth）
// 已解耦迁移至 client_lifecycle.go。
// 自定义模型注入与同步（handleInjectCustomModels, handleIntlModelSelection, syncInto, SyncCustomModels）
// 已解耦迁移至 client_models.go。

// Retain the legacy endpoint without sending either account a chargeable request.
func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "只接受 POST")
		return
	}
	writeErr(w, 403, "已停用跨账号计费探针；不会发送测试会话。")
}

func (s *Server) handleQuit(w http.ResponseWriter, r *http.Request) {
	// 只当转发服务用的模式下，界面那一页关掉**不等于**停服：
	// 注入到国内客户端的模型正指着这个端口，停了它们就一起废。
	// 想真停服请用托盘右键退出或 Ctrl+C（界面上也会如实提示）。
	if s.opts.Headless {
		s.note(ProxyLogEntry{Level: "info", Text: "收到界面关闭请求：当前是「只做转发」模式，服务继续运行"})
		writeJSON(w, map[string]any{
			"ok":      true,
			"stopped": false,
			"note":    "当前是「只做转发」模式，界面已关闭但服务继续运行；要停服请用托盘右键退出",
		})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "stopped": true})
	// 先回响应再关服务，否则界面拿不到确认。
	go func() {
		time.Sleep(120 * time.Millisecond)
		s.Shutdown()
	}()
}

func (s *Server) decodeRequest(w http.ResponseWriter, r *http.Request) (previewRequest, bool) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return previewRequest{}, false
	}
	var req previewRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return previewRequest{}, false
	}
	if _, err := variant.Get(req.Target); err != nil {
		writeErr(w, http.StatusBadRequest, "目标后端无效")
		return previewRequest{}, false
	}
	return req, true
}

func (s *Server) buildPreview(req previewRequest) (PreviewView, error) {
	res, err := runner.Prepare(runner.Options{
		Target:    req.Target,
		Native:    req.Native,
		ParentEnv: s.effectiveParentEnv(),
		Probe:     s.probe(),
	})
	if err != nil {
		return PreviewView{}, err
	}
	return toPreview(res), nil
}

func toPreview(res runner.Result) PreviewView {
	view := PreviewView{
		TargetID:    res.Target.ID,
		TargetName:  res.Target.DisplayName,
		TargetURL:   res.Target.Endpoint,
		HostID:      res.Host.ID,
		HostName:    res.Host.DisplayName,
		Executable:  res.Executable,
		ConfigPath:  res.ConfigPath,
		DataDir:     res.DataDir,
		CommandLine: res.CommandLine,
		Native:      res.Native,
		Warnings:    res.Warnings,
	}
	for _, c := range res.Changes {
		view.Changes = append(view.Changes, c.String())
	}
	return view
}

// ---------- 历史搬运 ----------

// 配置迁移（handleMigrateSurvey, handleMigrateApply）
// 已解耦迁移至 migratepage.go。

// ---------- 输出辅助 ----------

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	// 路径里会有中文，不要转成 \uXXXX。
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]string{"error": msg})
}

func shortBuild(b string) string {
	if len(b) > 8 {
		return b[:8]
	}
	return b
}

// NormalizeAddr 把用户给的 --addr 收拢到回环地址。
//
// 这个服务能启动本机进程，暴露到非回环地址等于把机器交出去。
// 因此不做"警告后放行"，直接拒绝。
func NormalizeAddr(addr string) (string, error) {
	if addr == "" {
		return "", nil
	}
	host := addr
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		host = addr[:i]
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return addr, nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("只允许监听回环地址，收到 %q", addr)
	}
	return addr, nil
}

// startTelemetryGuardian 在后台启动遥测自适应守护循环。
func (s *Server) startTelemetryGuardian() {
	if s.guardian == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-s.done
		cancel()
	}()
	s.guardian.Start(ctx)
}

// startGrowthGuardian 在后台启动猫咪旅行自适应巡检与每日任务全自动静默扫荡。
func (s *Server) startGrowthGuardian() {
	if s.growthGuardian == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-s.done
		cancel()
	}()
	s.growthGuardian.Start(ctx)
}

// GrowthGuardianStatus 返回当前猫咪后台守护器状态与是否存在。
func (s *Server) GrowthGuardianStatus() (growth.GuardianStatus, bool) {
	if s == nil || s.growthGuardian == nil {
		return growth.GuardianStatus{}, false
	}
	return s.growthGuardian.GetStatus(), true
}

// TriggerGrowthGuardian 手动立即唤醒后台守护器打理猫咪旅行。
func (s *Server) TriggerGrowthGuardian() {
	if s != nil && s.growthGuardian != nil {
		s.growthGuardian.TriggerNow()
	}
}

// TriggerDailySweep 手动触发一次每日任务全量扫荡。
func (s *Server) TriggerDailySweep() error {
	if s == nil {
		return fmt.Errorf("服务未初始化")
	}
	cred, err := s.domesticCred(s.probe())
	if err != nil {
		return fmt.Errorf("读取国内账号凭证失败: %w", err)
	}
	if cred.Token == "" {
		return fmt.Errorf("国内账号未登录或无有效 Token")
	}
	client := growth.NewClient("https://www.workbuddy.cn")
	sweepRes, err := client.SweepAll(cred)
	if err != nil {
		s.note(ProxyLogEntry{Level: "bad", Text: "⚡ [托盘调度] 每日成长任务扫荡失败：" + err.Error()})
		return err
	}
	s.note(ProxyLogEntry{Level: "ok", Text: fmt.Sprintf("⚡ [托盘调度] 今日成长任务扫荡完成，成功达标/入账 %d 项 (获得 +%d 积分)！", sweepRes.SuccessCount, sweepRes.TotalCreditEarned)})
	return nil
}

// handleTelemetry 返回当前遥测守护状态。
func (s *Server) handleTelemetry(w http.ResponseWriter, r *http.Request) {
	if s.guardian == nil {
		writeJSON(w, map[string]any{"running": false})
		return
	}
	writeJSON(w, s.guardian.GetStatus())
}

// handleCredentialImport 接收用户手动录入的 AccessToken，验证后落盘凭据文件。
func (s *Server) handleCredentialImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Side     string `json:"side"`
		Token    string `json:"token"`
		UID      string `json:"uid"`
		Nickname string `json:"nickname"`
		Activate *bool  `json:"activate"`
	}
	if err := decodeAccountMutation(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	targetID := variant.ID(strings.TrimSpace(req.Side))
	if targetID != variant.CN && targetID != variant.Intl {
		writeErr(w, http.StatusBadRequest, "不支持的目标档位")
		return
	}

	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeErr(w, http.StatusBadRequest, "Token 不能为空")
		return
	}

	// 探针校验：调用官方接口验证 Token 合法性，并自动补齐账号信息
	cred, err := usage.ValidateAndProbeToken(targetID, token, strings.TrimSpace(req.UID))
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "凭据验证失败: "+err.Error())
		return
	}

	if req.Nickname != "" {
		cred.Nickname = strings.TrimSpace(req.Nickname)
	}

	// 存入多账号保险库；默认激活，activate=false 时只纳管不抢占当前主账号
	setActive := true
	if req.Activate != nil {
		setActive = *req.Activate
	}
	acc := credential.Account{
		UID:      cred.UID,
		Nickname: cred.Nickname,
		Token:    cred.Token,
		Domain:   cred.Domain,
	}
	savedAcc, err := credential.SaveAccount(s.probe(), targetID, acc, setActive)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "保存凭据失败: "+err.Error())
		return
	}

	// 使缓存失效，下一次查用量时直接拉新账号
	usage.InvalidateLiveCache(targetID)
	s.clearAccountLiveCache(targetID, "")

	note := "凭据导入成功并已纳管至多账号库！"
	if savedAcc.Active {
		note = "凭据导入成功并已纳管且设为当前主账号！"
	}
	s.note(ProxyLogEntry{
		Level: "info",
		Text:  fmt.Sprintf("用户手动导入凭据成功（%s），UID: %s", targetID, cred.UID),
	})

	writeJSON(w, map[string]any{
		"ok":       true,
		"side":     string(targetID),
		"id":       savedAcc.ID,
		"uid":      cred.UID,
		"nickname": cred.Nickname,
		"active":   savedAcc.Active,
		"note":     note,
	})
}

// 多账号纳管、切换、删除、刷新与原生登录轮询
// （handleAccountsList, handleAccountSwitch, handleAccountDelete, handleAccountRefresh, handleAuthStart, handleAuthPoll）
// 已解耦迁移至 accounts.go。

// 国际端成长中心连续活跃打卡与阶梯积分兑换
// （handleGrowthStreak, handleGrowthRedeem）
// 已解耦迁移至 growthpage.go。

// handleFailoverSwitchToggle 读写 429/402 故障转移时是否自动切换主账号。
// 开启 = A 模式（默认，换号并写盘 active）；关闭 = B 模式（仅本次请求换号）。
func (s *Server) handleFailoverSwitchToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil || req.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "缺少 enabled")
		return
	}
	if err := s.updateConfig(func(c *config.Config) error {
		c.FailoverSwitchActive = req.Enabled
		return nil
	}); err != nil {
		writeErr(w, http.StatusBadRequest, "保存故障转移设置失败: "+err.Error())
		return
	}
	s.logf("账号故障转移策略已更新：自动切换主账号=%v", *req.Enabled)
	writeJSON(w, map[string]any{"ok": true, "failoverSwitchActive": *req.Enabled})
}

// handleChatProxyToggle 处理大模型转发代理策略更新（支持端口设置与开关）。
func (s *Server) handleChatProxyToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Enabled *bool   `json:"enabled"`
		Addr    *string `json:"addr"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求解析失败")
		return
	}

	var newAddr string
	var newOn bool

	if err := s.updateConfig(func(c *config.Config) error {
		if req.Addr != nil {
			trimmed := strings.TrimSpace(*req.Addr)
			if trimmed != "" {
				if _, err := config.NormalizeProxyURL(trimmed); err != nil {
					return err
				}
				c.ChatProxyAddr = trimmed
				on := true
				c.ProxyChatRequests = &on
			} else {
				c.ChatProxyAddr = ""
				off := false
				c.ProxyChatRequests = &off
			}
		} else if req.Enabled != nil {
			c.ProxyChatRequests = req.Enabled
			if !*req.Enabled {
				c.ChatProxyAddr = ""
			}
		}
		newAddr = c.ChatProxyAddr
		newOn = config.ProxyChatRequestsOn(*c)
		return nil
	}); err != nil {
		writeErr(w, http.StatusBadRequest, "保存代理设置失败: "+err.Error())
		return
	}

	s.logf("大模型出站代理策略已更新：走代理=%v, 地址=%s", newOn, newAddr)
	writeJSON(w, map[string]any{
		"ok":                true,
		"proxyChatRequests": newOn,
		"chatProxyAddr":     newAddr,
		"describe":          netroute.Describe(),
		"detectedProxyAddr": netroute.DetectedProxy(),
	})
}
