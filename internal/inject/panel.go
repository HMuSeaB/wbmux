package inject

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// PanelVersion 是注入脚本的版本号。
//
// 守护进程靠它判断"页面里那套面板是不是当前这版"：脚本改动后把版本 +1，
// 客户端里已注入的旧面板会在 3 秒内被自动替换，不需要用户刷新窗口。
//
// v17：额度行显示 剩余/总量，不再只有百分比。
// v21：胶囊配色从旧青绿统一到面板暖色（陶土橙 #D97757 系），
// 与 2026-11-20/21 面板换暖色是同一决策。
// v23：折叠态只留胶囊，弹层连 iframe 一起移出文档。
// v22 及以前弹层收起后仍以 display:none 的 400×600 元素留在 DOM 里，
// 结果客户端里所有居中浮层（设置、学生验证这类 iframe 弹窗）都被
// 推到右下角——用户看到的是"wbmux 没开也把我锁住了"。
// v24：顶栏加「印谱」入口（promptc 画布与透镜），两颗胶囊放进同一个
// 托盘自适应宽度；印谱弹层 440×620 同样收起即移出文档，与主弹层互斥。
// v25：印谱入口改为**仅当宿主配置了 promptcDir 时注入**（默认关闭）。
// wbmux 是通用工具，没配置的人不该看到别人的面板入口；未启用时注入
// 脚本连印谱的 DOM 都不生成。
const PanelVersion = "25"

// TagFor 返回某个 embed 地址（与 promptc 启用状态/地址）对应的注入标记。
//
// 标记里带上完整 URL 有三个作用：一是面板升级（版本号变）能触发重注入；
// 二是 wbmux 重启后令牌会变，旧 iframe 指向的地址失效——标记对不上，
// 守护就会把新令牌的地址重新推一遍，用户无感；三是 promptc serve 重启
// 换了端口或令牌时，印谱入口的地址也要跟着换。promptcEnabled 为 false
// （未配置 promptcDir）时第三段留空，与「启用但 promptc 没跑」区分开。
func TagFor(embedURL string, promptcEnabled bool, promptcURL string) string {
	pc := ""
	if promptcEnabled {
		pc = "1|" + promptcURL
	}
	return PanelVersion + "|" + embedURL + "|" + pc
}

// panelScriptTemplate 是注入到 WorkBuddy 渲染进程的挂载脚本。
//
// 布局约束（改之前先读）：
//   - 胶囊放在顶栏右侧托盘里（right:160px 避开窗口控制按钮）；
//   - 顶栏在 Electron 里是窗口拖拽区，**必须显式 no-drag**，否则真实鼠标
//     点击会被系统当成拖动标题栏吞掉——CDP 模拟点击能触发，用户点却没反应，
//     2026-11-16 实测踩过这个坑；
//   - 弹层关闭时必须是 display:none + pointer-events:none，只设透明度会留下
//     一块"隐形玻璃板"挡住下面的编辑区；
//   - 光 display:none 还不够：v22 以前收起的 400×600 弹层一直留在文档里，
//     客户端自己的居中浮层被挤到右下角（2026-12-11 用户报"wbmux 没跑也锁我"）。
//     现在收起就 pop.remove() + frame.remove()，文档里只剩托盘里的胶囊；
//   - 两个弹层互斥：开印谱就关 wbmux 弹层，反之亦然，避免两层重叠；
//   - 重注入前先调用上一版的 cleanup，移除旧节点与事件监听（幂等）。
const panelScriptTemplate = `(() => {
  const EMBED_URL = %%EMBED_JSON%%;
  const PROMPTC_ENABLED = %%PROMPTC_ENABLED_JSON%%;
  const PROMPTC_URL = %%PROMPTC_JSON%%;
  const TAG = %%TAG_JSON%%;
  const VERSION = %%VERSION_JSON%%;

  if (window.__wbmuxPanelCleanup) { try { window.__wbmuxPanelCleanup(); } catch (e) {} }
  ['wbmux-probe', 'wbmux-probe-card', 'wbmux-panel-dock', 'wbmux-panel-badge', 'wbmux-panel-pop', 'wbmux-seal-badge', 'wbmux-seal-pop', 'wbmux-panel-hint'].forEach(id => {
    const n = document.getElementById(id);
    if (n) n.remove();
  });

  // 顶栏右侧的胶囊托盘：wbmux 主胶囊 + 印谱入口并排，宽度随主胶囊文字自适应。
  const dock = document.createElement('div');
  dock.id = 'wbmux-panel-dock';
  Object.assign(dock.style, {
    position: 'fixed', top: '7px', right: '160px', zIndex: 99998,
    display: 'flex', alignItems: 'center', gap: '6px',
    pointerEvents: 'auto', userSelect: 'none',
  });
  // 顶栏是窗口拖拽区：不写这两行，真实鼠标点不到（CDP 模拟点击却能）
  dock.style.setProperty('-webkit-app-region', 'no-drag');
  dock.style.setProperty('app-region', 'no-drag');

  const badge = document.createElement('div');
  badge.id = 'wbmux-panel-badge';
  badge.innerHTML = '<span style="width:6px;height:6px;border-radius:50%;background:#D97757;display:inline-block"></span>'
    + '<span>wbmux</span>'
    + '<span id="wbmux-panel-stats" style="color:#9E988D;font-weight:500;max-width:280px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">连接中…</span>';
  Object.assign(badge.style, {
    display: 'flex', alignItems: 'center', gap: '6px',
    background: '#262422', color: '#C9C4BC',
    border: '1px solid rgba(217,119,87,0.35)', borderRadius: '999px',
    padding: '3px 12px', font: '600 11.5px/1.5 system-ui, sans-serif',
    cursor: 'pointer', userSelect: 'none', pointerEvents: 'auto',
  });
  badge.style.setProperty('-webkit-app-region', 'no-drag');
  badge.style.setProperty('app-region', 'no-drag');
  badge.title = 'wbmux 本机工作区面板';

  // 印谱入口只在宿主显式启用（wbmux config.json 配了 promptcDir）时创建。
  // wbmux 是通用工具，没配置的人连这个胶囊的 DOM 都不该有。
  let seal = null;
  if (PROMPTC_ENABLED) {
    seal = document.createElement('div');
    seal.id = 'wbmux-seal-badge';
    seal.innerHTML = '<span style="width:8px;height:8px;border-radius:2px;background:#C4452B;display:inline-block"></span>'
      + '<span>印谱</span>';
    Object.assign(seal.style, {
      display: 'flex', alignItems: 'center', gap: '5px',
      background: '#262422', color: '#C9C4BC',
      border: '1px solid rgba(196,69,43,0.4)', borderRadius: '999px',
      padding: '3px 10px', font: '600 11.5px/1.5 system-ui, sans-serif',
      cursor: 'pointer', userSelect: 'none', pointerEvents: 'auto',
    });
    seal.style.setProperty('-webkit-app-region', 'no-drag');
    seal.style.setProperty('app-region', 'no-drag');
    seal.title = 'promptc 印谱 · 画布与透镜（本机数据面）';
    if (!PROMPTC_URL) seal.style.opacity = '0.55';
  }

  function makePop(id, width, height) {
    const el = document.createElement('div');
    el.id = id;
    Object.assign(el.style, {
      position: 'fixed', top: '42px', right: '16px', zIndex: 99999,
      width: width, height: height, maxHeight: 'calc(100vh - 60px)',
      borderRadius: '12px', overflow: 'hidden',
      border: '1px solid rgba(217,119,87,0.25)',
      boxShadow: '0 12px 40px rgba(0,0,0,0.55)',
      background: '#1F1E1D',
      display: 'none', pointerEvents: 'none',
    });
    el.style.setProperty('-webkit-app-region', 'no-drag');
    return el;
  }

  const pop = makePop('wbmux-panel-pop', '400px', '600px');
  const frame = document.createElement('iframe');
  // 带版本参数：面板页升级后 src 变化，iframe 会重新请求，不会留在旧页面上。
  frame.src = EMBED_URL + (EMBED_URL.indexOf('?') >= 0 ? '&' : '?') + 'v=' + encodeURIComponent(VERSION);
  frame.setAttribute('allow', 'clipboard-write');
  Object.assign(frame.style, { width: '100%', height: '100%', border: '0', background: '#1F1E1D' });

  // 印谱弹层：440×620，atelier 在 ≤460px 下单列堆叠，适配 400 宽弹层。
  // 未启用时 prop / pframe 保持 null，任何地方都不创建。
  let prop = null;
  let pframe = null;
  if (PROMPTC_ENABLED) {
    prop = makePop('wbmux-seal-pop', '440px', '620px');
    pframe = document.createElement('iframe');
    pframe.src = PROMPTC_URL;
    pframe.setAttribute('allow', 'clipboard-write');
    pframe.title = 'promptc 印谱';
    Object.assign(pframe.style, { width: '100%', height: '100%', border: '0', background: '#1F1E1D' });
  }

  // 弹层只在展开时进 DOM。收起即整体移出文档：不在文档里的元素，
  // 再怎么排版也不会影响客户端自己的居中浮层（详见 v23 注释）。
  // opened: '' | 'wbmux' | 'promptc'，两个弹层互斥。
  let opened = '';
  function sync() {
    const wb = opened === 'wbmux';
    const pc = opened === 'promptc';
    if (wb) {
      if (!frame.parentNode) pop.appendChild(frame);
      if (!pop.parentNode) document.body.appendChild(pop);
      pop.style.display = 'block';
      pop.style.pointerEvents = 'auto';
    } else {
      pop.style.display = 'none';
      pop.style.pointerEvents = 'none';
      pop.remove();
      if (frame.parentNode) frame.remove();
    }
    if (pc && prop) {
      if (!pframe.parentNode) prop.appendChild(pframe);
      if (!prop.parentNode) document.body.appendChild(prop);
      prop.style.display = 'block';
      prop.style.pointerEvents = 'auto';
    } else if (prop) {
      prop.style.display = 'none';
      prop.style.pointerEvents = 'none';
      prop.remove();
      if (pframe.parentNode) pframe.remove();
    }
    badge.style.borderColor = wb ? '#D97757' : 'rgba(217,119,87,0.35)';
    if (seal) seal.style.borderColor = pc ? '#C4452B' : 'rgba(196,69,43,0.4)';
  }
  function onDocClick(ev) {
    if (!opened) return;
    const t = ev.target;
    if ((pop.parentNode && pop.contains(t)) || (prop && prop.parentNode && prop.contains(t)) || dock.contains(t)) return;
    opened = '';
    sync();
  }
  function onKey(ev) { if (ev.key === 'Escape' && opened) { opened = ''; sync(); } }

  // 无 URL 时的胶囊下方提示（2.6 秒自动消失）
  let hintTimer = null;
  function hint(text) {
    let el = document.getElementById('wbmux-panel-hint');
    if (!el) {
      el = document.createElement('div');
      el.id = 'wbmux-panel-hint';
      Object.assign(el.style, {
        position: 'fixed', top: '40px', right: '160px', zIndex: 100000,
        maxWidth: '300px', background: '#262422', color: '#E8E5E1',
        border: '1px solid rgba(217,119,87,0.35)', borderRadius: '8px',
        padding: '8px 10px', font: '500 11.5px/1.6 system-ui, sans-serif',
        boxShadow: '0 8px 24px rgba(0,0,0,0.45)', pointerEvents: 'none',
      });
      document.body.appendChild(el);
    }
    el.textContent = text;
    clearTimeout(hintTimer);
    hintTimer = setTimeout(() => { const n = document.getElementById('wbmux-panel-hint'); if (n) n.remove(); }, 2600);
  }

  badge.addEventListener('click', () => { opened = opened === 'wbmux' ? '' : 'wbmux'; sync(); });
  if (seal) {
    seal.addEventListener('click', () => {
      if (!PROMPTC_URL) {
        hint('promptc 未运行：在 prompt-compiler 目录执行 node scripts/promptc.mjs serve（或 ui），再点印谱');
        return;
      }
      opened = opened === 'promptc' ? '' : 'promptc';
      sync();
    });
  }
  document.addEventListener('click', onDocClick, true);
  document.addEventListener('keydown', onKey, true);

  // 指标更新入口：守护进程每轮通过 CDP 调它，把最新数字推进胶囊。
  // 走函数而不是直接改 DOM，是为了让"面板是否还在"由页面自己判断——
  // 用户刷新过窗口时这里自然返回 false，守护下一轮就会重新注入。
  window.__wbmuxPanelStats = (text, level) => {
    const el = document.getElementById('wbmux-panel-stats');
    if (!el) return false;
    el.textContent = text;
    el.style.color = level === 'bad' ? '#C25B4E' : (level === 'warn' ? '#D9A354' : '#9E988D');
    return true;
  };

  window.__wbmuxPanelCleanup = () => {
    document.removeEventListener('click', onDocClick, true);
    document.removeEventListener('keydown', onKey, true);
    clearTimeout(hintTimer);
    const h = document.getElementById('wbmux-panel-hint');
    if (h) h.remove();
    dock.remove();
    pop.remove();
    if (prop) prop.remove();
    delete window.__wbmuxPanelCleanup;
    delete window.__wbmuxPanelVersion;
    delete window.__wbmuxPanelStats;
  };

  dock.appendChild(badge);
  if (seal) dock.appendChild(seal);
  document.body.appendChild(dock);
  // 初始就是折叠态：只挂托盘（胶囊），弹层与 iframe 一律不进文档。
  window.__wbmuxPanelVersion = TAG;
  return {
    ok: true,
    badgeMounted: !!document.getElementById('wbmux-panel-badge'),
    sealMounted: !!(seal && document.getElementById('wbmux-seal-badge'))
  };
})()`

// renderPanelScript 把嵌入地址、promptc 启用状态与地址、注入标记、版本号填进挂载脚本。
//
// 单独拆出来是为了能测：占位符漏替换会让整段脚本在页面里语法错误，
// 而 CDP 那边只会报一句"注入脚本执行出错"，看不出是哪一处。
func renderPanelScript(embedURL string, promptcEnabled bool, promptcURL, tag string) string {
	embedJSON, _ := json.Marshal(embedURL)
	enabledJSON, _ := json.Marshal(promptcEnabled)
	promptcJSON, _ := json.Marshal(promptcURL)
	tagJSON, _ := json.Marshal(tag)
	versionJSON, _ := json.Marshal(PanelVersion)
	script := strings.ReplaceAll(panelScriptTemplate, "%%EMBED_JSON%%", string(embedJSON))
	script = strings.ReplaceAll(script, "%%PROMPTC_ENABLED_JSON%%", string(enabledJSON))
	script = strings.ReplaceAll(script, "%%PROMPTC_JSON%%", string(promptcJSON))
	script = strings.ReplaceAll(script, "%%TAG_JSON%%", string(tagJSON))
	return strings.ReplaceAll(script, "%%VERSION_JSON%%", string(versionJSON))
}

// Inject 把面板推入页面。幂等：重复调用会用新脚本替换旧实例。
//
// promptcEnabled 由宿主配置（wbmux config.json 的 promptcDir）决定：
//   - false：不生成印谱胶囊与弹层，页面只有 wbmux 胶囊；
//   - true 且 promptcURL 为空：印谱胶囊半透明，点击提示启动方式；
//   - true 且有地址：印谱胶囊可点开 440×620 的 promptc 面板。
func Inject(c *Client, embedURL string, promptcEnabled bool, promptcURL string, timeout time.Duration) (bool, error) {
	script := renderPanelScript(embedURL, promptcEnabled, promptcURL, TagFor(embedURL, promptcEnabled, promptcURL))

	raw, err := c.Evaluate(script, timeout)
	if err != nil {
		return false, err
	}
	var out struct {
		OK           bool `json:"ok"`
		BadgeMounted bool `json:"badgeMounted"`
		SealMounted  bool `json:"sealMounted"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out.OK && out.BadgeMounted, nil
}

// InstalledTag 返回页面中已注入面板的标记；没有则空串。
func InstalledTag(c *Client, timeout time.Duration) (string, error) {
	return c.EvalString(`(window.__wbmuxPanelVersion || '')`, timeout)
}

// UpdateStats 把指标文字推进胶囊。
//
// level 只影响文字颜色："warn" 黄、"bad" 红、其它保持灰。
// 页面里没有胶囊（用户刷新过窗口）时返回 false，不当作错误——
// 守护下一轮会重新注入。
func UpdateStats(c *Client, text, level string, timeout time.Duration) (bool, error) {
	textJSON, err := json.Marshal(text)
	if err != nil {
		return false, err
	}
	levelJSON, err := json.Marshal(level)
	if err != nil {
		return false, err
	}
	expr := fmt.Sprintf(`(window.__wbmuxPanelStats && window.__wbmuxPanelStats(%s, %s)) || false`, textJSON, levelJSON)
	return c.EvalBool(expr, timeout)
}
