# wbmux × prompt-compiler 联动说明

两个仓库各管一段，靠 `~/.promptc/run.json` 与 promptc 本地 HTTP 数据面解耦：

- **prompt-compiler**：提示词包（`examples/*`）、面板本体（`mcp/atelier.html`）、本地数据面（`promptc serve`）。包扫描/压印读写只有 `lib/` 一份实现。
- **wbmux**：把 promptc 面板嵌进 WorkBuddy。负责发现/探活 promptc、启动时自动托管 `promptc serve`、经 CDP 把顶栏「印谱」胶囊注入 WorkBuddy 渲染进程。
- 边界：wbmux 不复制 promptc 的扫描逻辑或前端；prompt-compiler 不知道 wbmux 存在。两边只认 `run.json` + HTTP 契约（详情见 prompt-compiler `docs/harness-adapters.md`）。

## 组件分工

| 位置 | 职责 |
|---|---|
| prompt-compiler `lib/packages.mjs`、`lib/proof.mjs` | 包扫描 / 分层 / 正文、`.proof-state.json` 读写（唯一实现） |
| prompt-compiler `lib/serve.mjs` | `promptc serve`：只绑 `127.0.0.1` + token，写 `~/.promptc/run.json` |
| prompt-compiler `mcp/atelier.html` | 三区面板；见到 `__PROMPTC_HTTP__` 跳过 MCP 握手走 HTTP boot；≤460px 单列 |
| wbmux `internal/promptc` | `Lookup()` 读 `run.json` + `/api/health` 探活；`EnsureRunning` / `KeepRunning` 托管子进程 |
| wbmux `internal/inject/panel.go`（v24） | 顶栏托盘 + 印谱胶囊 + `wbmux-seal-pop`（440×620）；`TagFor(embed, promptc)` 纳入 promptc 地址 |
| wbmux `cmd/wbmux/cmd_gui.go` | 启动时拉起 `promptc.KeepRunning`，退出时停掉自己托管的进程 |
| wbmux `cmd/wbmux/cmd_inject.go` | `wbmux inject` 一次性注入同样带印谱地址 |

## 启动链路

用户只开 wbmux（`wbmux.exe gui` / 双击 exe）：

1. `cmd_gui.go` 读 `~/.wbmux/config.json` 的 `promptcDir`。
2. `promptc.KeepRunning` 立即检查：`Lookup()` 读 `~/.promptc/run.json`，用 `X-Promptc-Token` 打 `/api/health`，确认 200 且 `{ok:true, name:"promptc"}` 才算活着；**活着就不动**（尊重你手动起的 `promptc serve`）。
3. 没活 → spawn `node <promptcDir>/scripts/promptc.mjs serve --port 0`，工作目录为 promptcDir，输出追加到 `~/.wbmux/promptc-serve.log`。
4. promptc 把地址/令牌写进 `~/.promptc/run.json`。
5. wbmux 守护每 3 秒（`inject.RunDaemon`）调用 `promptc.Lookup()`；地址进入 `TagFor`，变了就经 CDP 重注入顶栏托盘（`wbmux` 主胶囊 + 朱红「印谱」胶囊）。
6. 点「印谱」→ `wbmux-seal-pop` 的 iframe 打开 `/ui/atelier?t=…`，页面带 `__PROMPTC_HTTP__` 直接走 HTTP 数据面；页面里的「投递」写 `POST /api/dispatch` 并复制到剪贴板。
7. wbmux 退出（`/api/quit`、托盘退出）→ `KeepRunning` 的 ctx 取消 → 停掉自己拉起的 node（1500ms 内没退就 Kill）→ 按 pid 匹配删除 `run.json`；**你手动起的 promptc 不会被停**。
8. 托管进程万一中途死掉：`KeepRunning` 每 5 秒复查，发现 `Lookup()` 为空且自己托管过就重新拉起。

## 配置

`~/.wbmux/config.json`：

```json
{ "promptcDir": "D:/4rchive/Code/design/prompt-compiler" }
```

- 留空或删掉：不托管，需要手动 `node scripts/promptc.mjs serve`（或双击 `promptc-serve.bat`）。手动起了之后 wbmux 守护照样能发现并点亮印谱。
- 想直接在浏览器里看《画布与透镜》：双击 prompt-compiler 根目录的 `promptc-ui.bat`（`promptc ui`）。已有活着的实例（包括 wbmux 托管的那一个）会直接复用打开，不会重复起服务抢 `run.json`；没有才新起。
- 端口每次随机（`--port 0`），重启换端口/令牌由 `TagFor` 自动重注入，不需要重启 WorkBuddy。

## 速查

- `~/.promptc/run.json`：`url / origin / port / token / pid / repoRoot / startedAt`。
- `/api/health` 的 `X-Promptc-Token` 头 + `{ok, name}` 校验是唯一探活方式；只认回环 http 地址。
- 日志：`~/.wbmux/gui.log`（搜索「已托管 promptc serve」）、`~/.wbmux/promptc-serve.log`（服务 stdout/stderr）。
- 顶栏 DOM：`wbmux-panel-dock`（托盘）、`wbmux-panel-badge`、`wbmux-seal-badge`、`wbmux-seal-pop`（印谱弹层）、`wbmux-panel-pop`（主弹层）。
- 两弹层互斥；收起时连 iframe 一起移出 DOM（避免 400×600 隐形元素把客户端居中浮层挤走）。

## 常见问题

- **印谱胶囊半透明**：promptc 没在跑。查 `promptcDir` 是否指对、`~/.promptc/run.json` 是否被写、`~/.wbmux/promptc-serve.log` 是否有 node 报错（例如 PATH 里没有 node）。
- **顶栏完全没有胶囊**：WorkBuddy 不是带调试端口启动的（要从 wbmux 里点「重启客户端」），或升级到剥离调试端口的版本（5.14+ 已知，目前锁在 5.13.2）。
- **点印谱弹层空白**：iframe 指向的 promptc 端口已经没了（wbmux 退出后页面里残留旧 DOM 属正常）；重启 wbmux 后守护会重新注入新地址。
- **改了 `atelier.html`**：promptc 侧立刻生效（重开弹层会重新加载），不用重编 wbmux。

## 上下文长度与缓存

wbmux 面板里的「上下文长度」滑块（200K / 300K / 600K / 1M）是**压缩阈值**，写的是用户级环境变量 `CODEBUDDY_AUTO_COMPACT_WINDOW`，客户端**下次启动**才读得到：

- 它只改一个本地阈值，不改变发给模型的 system prompt / 工具 / 历史前缀 → **不会直接掉模型端的 prompt 缓存**；也不碰会话 jsonl、wbmux 的网关审计/用量统计/会话索引，与 promptc 印谱数据面也无关。
- 档位调**小**：原本没到压缩线的长会话更早触发自动压缩；历史被摘要/裁剪后前缀变了，那时缓存命中才会失效，且本会话记得的细节变薄。
- 档位调**大**：压缩更晚，更多历史原样留在前缀里，更容易继续命中旧缓存。
- 生效要重启客户端；重启不丢会话（会话落盘在本地 jsonl），同一会话续聊时前缀没变就仍能命中缓存。

## 回滚 / 关闭

- 关闭托管：把 `promptcDir` 置空或删掉，重启 wbmux。
- 印谱胶囊没有独立开关：promptc 活着就亮、停掉就半透明；彻底移除需回滚 `internal/inject/panel.go`（v24 → v23）并重编 wbmux。
