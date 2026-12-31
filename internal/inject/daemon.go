package inject

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// DefaultCDPPorts 是约定的调试端口：国内版 9222、国际版 9223
// （与 internal/launch.DebugPort 保持一致）。
//
// 守护必须两个都扫：用户可能只开国际版——那时代码里写死 9222 就会永远
// 连不上，表现为"我明明是从 wbmux 启动的，胶囊却没出现"（2026-11-16 实际踩到）。
var DefaultCDPPorts = []int{9222, 9223}

// StatsProvider 由调用方提供胶囊上的指标文字与告警等级。
//
// 分开成回调而不是在本包里读审计：inject 只负责"把东西挂上去"，
// 什么数据、怎么算，属于 wbmux 自己的业务。
type StatsProvider func() (text, level string)

// RunDaemon 常驻保持注入与指标刷新。
//
// 每 3 秒对每个端口做一次：连调试端口 → 读页面里的注入标记，不一致就重注入；
// 一致就把最新指标推进胶囊。覆盖三种情况而不需要任何用户操作：
//   - 客户端重启（页面里的 DOM 全没了）→ 重注入；
//   - wbmux 自己重启换了令牌 → 标记里带着旧 URL，对不上 → 用新地址重注入；
//   - 面板脚本升级 → 版本号变了 → 自动替换。
//
// onOpenConversation 每轮收到"客户端界面当前打开的会话 id"（读不到或断连时为空串）：
// 面板的「当前对话」靠它区分"眼前这个会话"与"另一项目正在跑的会话"——
// 只看 jsonl 的 mtime 时，多开的会话会把当前对话抢走（2026-12-30 用户报）。
//
// 端口连不上（客户端没带调试参数、或该档位没开）就静默跳过——这是常态，
// 不该往日志里刷错误。
//
// promptcState 每轮现查印谱入口状态：(enabled, url)。enabled 为 false 表示
// 宿主没配 promptcDir——注入脚本不生成印谱入口，标记也不带 promptc 段；
// enabled=true、url 空表示配了但 promptc 没跑（半透明胶囊 + 点击提示）；
// enabled=true、url 非空则照常展示。url 变化（promptc 重启换端口/令牌）时
// 标记对不上，守护自动重注入。
func RunDaemon(ctx context.Context, embedURL func() string, promptcState func() (bool, string), stats StatsProvider, onDetach func(), onOpenConversation func(id string)) {
	attached := false
	run := func() {
		anyConnected := false
		openConv := ""
		url := embedURL()
		pEnabled, pURL := false, ""
		if promptcState != nil {
			pEnabled, pURL = promptcState()
		}
		// 每轮现查：--remote-debugging-port=0 的会话重启后端口会变，
		// 缓存端口列表会让守护一直连旧端口。
		for _, p := range DiscoverPorts() {
			injected, connected, convID := Sync(p, url, pEnabled, pURL, stats)
			_ = injected
			if connected {
				anyConnected = true
				if convID != "" {
					openConv = convID
				}
			}
		}
		if onOpenConversation != nil {
			if anyConnected {
				onOpenConversation(openConv)
			} else {
				// 客户端退出了：上一次读到的会话不该继续冒充"当前打开的对话"。
				onOpenConversation("")
			}
		}
		// 从"挂着"变成"全断"：客户端重启后丢了调试端口，这是最常见的
		// 静默失效（胶囊突然消失、面板打不开）。提示一次，让用户知道
		// 不是坏了，只是需要从 wbmux 重启一次客户端。
		if attached && !anyConnected && onDetach != nil {
			onDetach()
		}
		attached = anyConnected
	}
	run()
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// lastPushed 记住每个端口上次成功推进胶囊的 (text, level)：文本没变就
// 不推，省掉每 3 秒一次无意义的 CDP Runtime.evaluate。刚重注入的胶囊
// 除外——新 DOM 里还没有数字，哪怕文本和上次一样也得推一次。
var (
	lastPushedMu sync.Mutex
	lastPushed   = map[int]pushedStats{}
)

type pushedStats struct {
	text  string
	level string
}

// Sync 检查一次：按需注入，并把指标推进胶囊。
//
// 返回 injected 表示这一轮真的做了注入；connected 表示调试端口连通。
// 两者分开是因为调用方要判断"客户端还在、但面板掉了"——那时 connected
// 为 true 而 injected 可能一直 false。
// conversationID 是界面当前打开的会话（读不到为空串）。
//
// promptcEnabled 来自宿主配置；promptcURL 是印谱入口指向的 promptc 数据面
// 地址（空串表示没运行但配置已启用）。
func Sync(port int, embedURL string, promptcEnabled bool, promptcURL string, stats StatsProvider) (injected, connected bool, conversationID string) {
	if embedURL == "" {
		return false, false, ""
	}
	c, err := Dial(port, 2*time.Second)
	if err != nil {
		return false, false, ""
	}
	defer c.Close()

	// 端口连上就算 connected，后面无论注入成功与否都不影响这个事实。
	injected = false

	// 一次 Runtime.evaluate 查完四件事：面板标记、路由钩子、主题样式状态、
	// 界面当前打开的会话 id。以前每轮 3 秒要发 4 次 evaluate（其中一次内嵌
	// 6KB CSS），在渲染进程里反复执行脚本；现在稳态只有这一次轻量探测，
	// 样式没变化就不再重写。
	st, err := probePanelState(c, 2*time.Second)
	if err != nil {
		return false, true, ""
	}
	if st.Tag != TagFor(embedURL, promptcEnabled, promptcURL) {
		if ok, err := Inject(c, embedURL, promptcEnabled, promptcURL, 5*time.Second); err == nil && ok {
			injected = true
		}
	}

	// 路由钩子装一次就够：之后切页会通过 __wbmux_route_kick__ 主动催一轮，
	// 不必等 3 秒巡检。装在主题活动之前，第一次切入页面就能被接住。
	if !st.Hook {
		_ = ensureRouteHook(c)
	}

	// 界面优化：独立 style 标签，按内容 hash 比对。改 ~/.wbmux/theme.css
	// 之后最多 3 秒自动生效，不用重启客户端，也不影响胶囊。
	css := ThemeCSS()
	if st.ThemeHash != themeHash(css) || !st.ThemePositionOK {
		_, _ = EnsureTheme(c, css)
	}

	// 指标刷新放在注入之后：刚注入的新胶囊先拿到数字，不用等下一轮。
	// 文本与等级都没变时跳过推送——3 秒巡检只负责"注入标记还在不在"，
	// 不负责把同一行数字反复重写一遍。
	if stats != nil {
		if text, level := stats(); text != "" {
			lastPushedMu.Lock()
			prev, seen := lastPushed[port]
			unchanged := seen && !injected && prev.text == text && prev.level == level
			lastPushedMu.Unlock()
			if !unchanged {
				if ok, _ := UpdateStats(c, text, level, 2*time.Second); ok {
					lastPushedMu.Lock()
					lastPushed[port] = pushedStats{text: text, level: level}
					lastPushedMu.Unlock()
				}
			}
		}
	}
	return injected, true, st.ConversationID
}

// panelProbe 是页面当前注入状态的一次快照。
type panelProbe struct {
	Tag             string `json:"tag"`
	Hook            bool   `json:"hook"`
	ThemeHash       string `json:"themeHash"`
	ThemePositionOK bool   `json:"themePositionOk"`
	// ConversationID 是界面当前打开的会话 id（读不到为空）。
	ConversationID string `json:"conversationId"`
}

// probePanelState 用一次轻量 Runtime.evaluate 取回面板/钩子/主题状态与当前会话 id。
//
// 当前会话 id 的读法：客户端顶栏的会话标题节点 .workbuddy-topbar-title--session
// 往上走 React fiber，最近的 ConversationRouteHeaderContent / AutomationRouteProvider
// / EngineConversationTitlebarRuntime 的 props 里带着 routeConversationId /
// conversationId（2026-12-30 在本机 5.13.2 上实测）。renderer 没有把"当前打开的
// 会话"写到任何稳定可读的全局或 URL 上（路由只有 "/"，sessionStorage 里那条
// daemon-recovery 瞬时就删），fiber 是唯一能区分"界面打开的那个"与"最近写入
// 的那个"的来源。读不到就返回空串，调用方退回 jsonl mtime 推断。
func probePanelState(c *Client, timeout time.Duration) (panelProbe, error) {
	expr := `(function () {
  var el = document.getElementById("wbmux-theme");
  var head = document.head || document.getElementsByTagName("head")[0];
  var hash = "", posOk = false;
  if (el) {
    hash = el.getAttribute("data-wbmux-hash") || "";
    posOk = !!head && el.parentNode === head;
    if (posOk) {
      for (var sib = el.nextElementSibling; sib; sib = sib.nextElementSibling) {
        if (sib.tagName === "STYLE" || sib.tagName === "LINK") { posOk = false; break; }
      }
    }
  }
  var convId = "";
  var titleEl = document.querySelector(".workbuddy-topbar-title--session");
  if (titleEl) {
    var fk = Object.keys(titleEl).filter(function (k) { return k.indexOf("__reactFiber$") === 0; })[0];
    var f = fk ? titleEl[fk] : null;
    for (var i = 0; i < 25 && f; i++, f = f.return) {
      var pp = f.memoizedProps;
      if (!pp || typeof pp !== "object") continue;
      var cid = pp.routeConversationId || (typeof pp.conversationId === "string" ? pp.conversationId : "");
      if (typeof cid === "string" && /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(cid)) {
        convId = cid;
        break;
      }
    }
  }
  return JSON.stringify({
    tag: window.__wbmuxPanelVersion || "",
    hook: !!(window.__wbmux_route_hook && window.__wbmux_route_kick__),
    themeHash: hash,
    themePositionOk: posOk,
    conversationId: convId
  });
})()`
	raw, err := c.EvalString(expr, timeout)
	if err != nil {
		return panelProbe{}, err
	}
	var p panelProbe
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return panelProbe{}, err
		}
	}
	return p, nil
}
