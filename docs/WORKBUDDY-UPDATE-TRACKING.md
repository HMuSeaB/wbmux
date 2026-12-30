# WorkBuddy 版本跟进与写盘回归计划

> 状态：**暂停在「观察」阶段**（2026-12-14）；**2026-12-25 已补做 5.13.2 与 5.14.1 只读解包对比**（见 §6、§7），数据已备份，物理锁已关，尚未升级。
> 关联：wbmux `450e811`（面板解包对比）、`4dfea00`（沙箱日志清理）、`internal/asarx`、
> 以及 zerogravity-src 的写盘守护卡（io-guard，`892df0d`）。

## 1. 现状（已核实的事实，不是推测）

| 项 | 值 |
|---|---|
| 已安装 | 壳 `37.10.3-42` / appVersion `5.8.3`（2026-10-15 构建） |
| 已下载解包 | 壳 `37.10.3-43` / `5.9.3`（2026-10-27 构建），SHA256 与 winget 清单一致 |
| 渠道上更新的 | Store 通道 `5.11.3`；国际版 `5.9.4` |
| 5.8.3 → 5.9.3 的关键差异 | 沙箱内核 `5.8.6 → 5.9.5`；新增 `@genie/agent-harness`（43.9 MB）；移除 `openai` / `@openai/agents-core` / `@opentelemetry/otlp-*`；asar 96.5 → 182 MB |
| 安装包留存 | `D:/4rchive/_wbpkg/WorkBuddy-5.9.3.exe`（430 MB）。解包目录（1.6 GB）已删除，随时可用面板重解 |
| 2026-12-25 补 | 已留存 `WorkBuddy_5.8.3_User_X64_nullsoft_zh-CN.exe`（441 MB，sha256 `824de10f…6c03c`，与 winget 清单一致）= 回退包；`WorkBuddy_5.13.2_User_X64_nullsoft_zh-CN.exe`（469 MB，sha256 `b0d42262…c110b`）= 对比目标。两包均在 `D:/4rchive/_wbpkg` |

已知的写盘基线（本机实测，2026-12-14）：

- `logs/sandbox/<YYYYMMDD>/sandbox_center_*.log`：单文件无上限（实测 74 MB / 20.5 MB 仍在长），
  重的一天 142 MB；客户端自己只滚动 7 天。
- Antigravity 侧 `agyhub_summaries_proto.pb`：任务活跃期 125 KB × 5–7 次/分。
- 中控 `safety_monitor_state.json`：省写模式下 ≤1 次/分钟（官方默认 10 s）。

## 2. 决定：先不升级

理由：

1. 5.9.3 / 5.11.3 的**写盘行为未知**，解包只能看到版本号与代码组成，看不到运行时频率；
2. 升级会覆盖客户端安装目录，且当前开着「防强制更新物理锁」，需要先手动关掉才能升；
3. 当前写盘已经被两层手段压住（io-guard 省写模式 + `wbmux storage sandbox` 清理），
   没有「不升就出事」的压力。

## 3. 待办（按节奏，不限期）

### Phase 1 · 补全版本链（约 5 分钟，随时可做）

- [ ] 下载 Store 通道 `5.11.3`（msix 容器，`winget download` 或直链），用面板「解包并对比」跑一次
- [ ] 重点看两处：沙箱内核版本目录、`cli/` 下新包；确认 5.9.5 之后有没有再进一版
- [ ] 把结论补进本文档的差异表

### Phase 2 · 升级窗口（需要 15–30 分钟不被打断）

- [ ] 备份：`%APPDATA%\WorkBuddy`（用户数据）+ 记录当前 `version` 与 asar 摘要
- [ ] 面板关闭「防强制更新物理锁」（否则升级会被自己拦住）
- [ ] 安装 `5.9.3`（或届时最新的稳定版），启动一次，确认能登录、会话在
- [ ] 升级后立刻做写盘回归（见 §4），采样 30 分钟

### Phase 3 · 判定（升级后当天）

- [ ] 若沙箱日志的「天增量」明显低于 142 MB 量级 → 说明官方改了，考虑把面板「写盘守护」保留在省写，观察一周
- [ ] 若 Antigravity `pb` 重写频率降到 1 次/分以下 → 在 io-guard 卡上点「一键恢复官方写入」，退出省写
- [ ] 若两者都没变 → 保持省写，`storage sandbox --retain 7` 维持现状

### Phase 4 · 清理策略复盘（一周后）

- [ ] 看 `logs/sandbox` 的自然增长（客户端 7 天滚动 + 我们的面板清理是否重复）
- [ ] 若面板清理实际很少触发 → 说明客户端滚动够用，把面板那一类降级为「只读展示」
- [ ] 若仍频繁触发 → 考虑把保留期从 7 天调到 3 天（面板 `retainDays` 参数已支持）

## 4. 验收命令

```bash
# 写盘行为（Antigravity 侧）
curl -s -X POST http://127.0.0.1:9527/api/io-guard/probe | jq '.upstream, .verdict'

# 沙箱日志（WorkBuddy 侧）：先预演，确认天目录清单
wbmux storage sandbox --retain 7
# 确认后再执行
wbmux storage sandbox --retain 7 --yes

# 版本对比（面板同源接口）
curl -s "http://127.0.0.1:<port>/api/update/inspect?dir=D:/4rchive/_wbpkg&t=<token>"
```

面板入口：「双开与启动」页 →「安装包解包与版本对比」；「存储清理」页 →「命令审计日志」。

## 5. 风险与回滚

| 风险 | 处置 |
|---|---|
| 升级后登录态丢失 | 升级前备份 `%APPDATA%\WorkBuddy`；wbmux 的「切回 pro 主号」可快速恢复快照 |
| 升级后写盘更凶 | 沙箱日志用 `wbmux storage sandbox --yes` 随时清；io-guard 已是 throttle |
| 升级破坏本地配置（模型注入、排除规则） | 面板「自定义模型 / 存储清理 → 排除规则守护」会按需补回 |
| 想退回旧版 | `D:/4rchive/_wbpkg/WorkBuddy-5.9.3.exe` 是向前；回退需要旧版包，**目前没有留存 5.8.3 安装包**——若要回退能力，升级前先 `winget download` 一份 5.8.3 |

> 最后一条要在 Phase 2 之前补做：先留 5.8.3 的安装包，再升级。否则回退只能靠重装最新版。

---

## 6. 2026-12-25：5.13.2 只读解包对比（已完成，未升级）

### 6.1 包与校验

| 项 | 5.8.3（回退包） | 5.13.2（对比目标） |
|---|---|---|
| 文件 | `_wbpkg/WorkBuddy_5.8.3_User_X64_nullsoft_zh-CN.exe` | `_wbpkg/WorkBuddy_5.13.2_User_X64_nullsoft_zh-CN.exe` |
| 大小 | 441,094,104 B | 469,379,968 B |
| sha256 | `824de10f…5366c03c`（= winget 清单） | `b0d42262…045c110b`（= winget 清单） |
| 壳 `version` | `37.10.3-42` | `37.10.3-47` |
| 安装包内 app 版本 | 5.8.3 | 5.13.2 |

解包目录（缓存，可删）：`C:\Users\36230\.wbmux\generated\unpack\WorkBuddy_5.13.2_User_X64_nullsoft_zh-CN\payload\versions\5.13.2\`。

### 6.2 asar 头部对比（面板 `/api/update/diff` 同源数据）

| 指标 | 5.8.3（已装） | 5.13.2（解包） |
|---|---|---|
| 文件数 | 14,474 | 13,805 |
| 体积 | 711,557,855 B（~712 MB） | 844,758,881 B（~845 MB） |
| 沙箱内核目录 `versionDirs` | `sandbox/5.8.6` | `sandbox/5.13.15` |
| 增 / 删 / 改 | — | +8,763 / −9,432 / 649 |

按目录归类的增删改（文件数 / 体积）：

- 新增：`renderer/assets` +3,517（113 MB，前端重打包）；`node_modules/@modelcontextprotocol` +1,024；`node_modules/@genie` +857（54 MB，`agent-harness`）；`resources/extensions` +579（84.5 MB）；`node_modules/effect` +550；`resources/plugins` +538；`cli/vendor` +30（51.6 MB，新沙箱内核）；`cli/builtin` +66；`cli/dist` +103（8.9 MB）。
- 移除：`node_modules/@opentelemetry` −3,430（20.9 MB）；`renderer/assets` −1,266；`node_modules/@openai` −771；`node_modules/openai` −691；`node_modules/@tencent` −562；`resources/extensions` −151；`cli/vendor` −64（42.8 MB，旧沙箱 5.8.6）。
- 改动：`resources/plugins` 280 个；`node_modules/@tencent` 21 个（210 MB）；`resources/templates` 24 个；`cli/dist` 2 个（14.8 MB）；`cli/product.json`、`cli/bin` 7 个。

### 6.3 三处重点结论

1. **沙箱内核版本目录**：`cli/vendor/sandbox/5.8.6` → `cli/vendor/sandbox/5.13.15`（5.13.2 里只剩 5.13.15 一个版本目录，内含 `betterleaks.exe` 24.1 MB、`sandbox-center.exe` 16.1 MB、`sandbox-cli.exe` 4.3 MB）。写盘行为是否变好仍未知，只能升级后回归采样。
2. **`cli/` 下的新包**：
   - `cli/builtin/` 新增 `mod-templates`（42 个）、`web-mods`（9）、`remote-host`（8）、`skills`（6）、`mods`（1）——之前没有；
   - `cli/dist/` 新增 `lazy-lite-wb/`（103 个分块，原单文件 `codebuddy-lite-wb.mjs` 由 9.5 MB 变为 14.8 MB）；
   - `resources/extensions/` 新增 `ima`（139 个）、`library`（83）、`lexiang`（31）、`agent-mail`（28）、`layout-demo`（28）、`tdocs`（19）、`remote-desktop`（8）、`design-miora`（20）、`design-ardot`（5）；`im-channels` 被大幅重写（+129 / −109）；
   - 顶层新目录：`resources/wbnet-engine`、`resources/trajectory-devtools`；`WorkBuddyUpdateService.exe` 出现在安装器 payload 顶层（5.8.3 没有）。
   - `cli/product.json` 的 `prompts` 数组 128 → 134 条，含 `content_policy` 的仍是 `prompts[1]`（19,831 → 23,569 字符）。
3. **补丁命中点（安装目录 17 个文件 + `~/.workbuddy` 插件缓存 4 个 prompt.tpl、缓存 json 1 个）**：安装目录 17 个**全部仍在** 5.13.2 中，其中 16 个内容有变、1 个未变（`resources/templates/workbuddy-quick-prompt.tpl`）。
   - `cli/dist/codebuddy-lite-wb.mjs`：`content_policy` 出现 4 次（5.8.3 原版 3 次），`user_query` 31 次（原 28），结构还在但脚本重打包过；
   - `cli/product.json`：结构同形（`prompts[1].template` 仍带 `content_policy`）；
   - `resources/templates/*.tpl`：12 个命中文件全在，其中 11 个改动；`content_policy` 计数与 5.8.3 一致（prompt 类模板 2 次）；
   - `resources/plugins/workbuddy-builtin/welcomemode/{code,design,work}/prompt.tpl` 全在且都改了；另新增 `welcomemode/claw/`（含 `prompt.tpl`、`agents/claw.md`、`settings.json`）——补丁工具 v3.8.3 没有 claw 这一路模式。
   - 补丁工具本体不在本机可搜索路径（只剩 `%LOCALAPPDATA%/WorkBuddyPatch` 的日志与备份），无法离线试跑命中，只能升级后看 `install.log`。

### 6.4 升级前置事项（Phase 2 之前）

- `%APPDATA%\WorkBuddy` 实际是**空目录**（0 字节），真实用户数据在 `C:\Users\36230\.workbuddy`——备份对象应换成后者（或至少 `plugins`、`cache/acc-product-config-v3.json`、`app/app-config.json`）。
- 回退包已就位：`_wbpkg/WorkBuddy_5.8.3_User_X64_nullsoft_zh-CN.exe`。
- 仍需：关物理锁 → 装 5.13.2 → 启动验证登录/会话 → 重跑补丁工具看命中 → 写盘回归采样 30 分钟。
- 未决风险：`welcomemode/claw` 无对应补丁模式；`codebuddy-lite-wb.mjs` 重打包后旧串匹配可能部分落空（install.log 会显示命中数）。

---

## 7. 2026-12-25 23:40：真正会装的是 5.14.1（客户端已自下），备份已做

### 7.1 状态核实

- 面板 `/api/client-update`：`enabled:false`、`downloadLocked:false`、`status:"official"`、`modifiedCount:0` —— **物理锁已经是关的**，官方更新通道已恢复。
- 客户端自己的暂存目录 `%LOCALAPPDATA%\Temp\workbuddy-update-x64\WorkBuddy-Setup-5.14.1.47406142.exe`（509 MB，12-25 15:47，ProductVersion 5.14.1）。
  → 点「重启更新」装的是 **5.14.1**，不是界面提示的 5.13.2（winget 最新也才 5.13.2，5.14.1 只在客户端通道上）。
- 全文备份：`D:\4rchive\Backups\WorkBuddy-5.8.3-data-20261225\`（robocopy，112,133 文件 / 6.083 GB；日志 `WorkBuddy-5.8.3-data-20261225.robocopy.log`）。
  8 个写锁文件没复制到：`app/session/Network/Cookies`、`app/session/Network/Cookies-journal`、`Partitions/{agent-browser-preview-webview,genie-webview,lexiang,tdoc-import,tdoc-preview}/Network/Cookies` —— 均在运行中被占用；升级不动 `.workbuddy`，这些文件原地保留。

### 7.2 5.14.1 只读解包对比（同样是 `/api/update/unpack` → 解到 `~/.wbmux/generated/unpack/WorkBuddy-Setup-5.14.1.47406142/`）

| 指标 | 5.8.3 | 5.13.2 | **5.14.1** |
|---|---|---|---|
| 壳 `version` | 37.10.3-42 | 37.10.3-47 | 37.10.3-47 |
| asar 文件数 / 体积 | 14,474 / 712 MB | 13,805 / 845 MB | **15,042 / 921 MB** |
| 沙箱内核 | 5.8.6 | 5.13.15 | **5.14.9** |
| 增 / 删 / 改 | — | +8,763 / −9,432 / 649 | **+10,220 / −9,652 / 668** |

与 5.13.2 同方向的差异（多出来的主要是 `resources/extensions` +962 个、`resources/plugins` +608、`renderer/assets` +4,072、`node_modules/@modelcontextprotocol` +1,238；`renderer/pdfjs` −185）。

命中点：安装目录 17 个文件**全在**，且 17 个**全部改动**（5.13.2 时 quick-prompt 未变，5.14.1 也变了）。
- `cli/dist/codebuddy-lite-wb.mjs`：`content_policy` 4 次、`user_query` 31 次（5.13.2 同）。
- `cli/product.json`：`prompts` 128 → 132 条，`content_policy` 仍在 `prompts[1]`（25,547 字符）。
- `welcomemode/claw/prompt.tpl` 也在（仍无对应补丁模式）。

### 7.3 结论

- 可以现在更新：锁已开、备份已落盘、回退包在 `_wbpkg`。
- 提醒：界面写 5.13.2，实际装 5.14.1；升级后立刻重跑补丁工具 v3.8.3 看 `install.log` 命中，再按 §4 采写盘 30 分钟；不对就装 `WorkBuddy_5.8.3_User_X64_nullsoft_zh-CN.exe` 回退。

---

## 8. 2026-12-25 23:55：5.14.1 已装（升级完成）

- 布局变了：`D:\Tools\WorkBuddy\versions\5.14.1\`（含 `WorkBuddy-app.exe`、`resources/`）；根目录 `WorkBuddy.exe` 变成 launcher（RepairApp.exe 是其修复弹窗）；根目录不再有 `version` 文件、`resources/`。
- 补丁已在 23:55 重打：`versions/5.14.1/resources/install-manifest.json` 的 `hashesRefreshedAt` 变为 2026-12-25T15:55:17Z，并留了 `install-manifest.json.wbpatch.orig`；`workbuddy-prompt.tpl` 34,230 B（含 `[OUTPUT SHAPE & ROLE DEFINITION]` 段）；`welcomemode/{claw,code,design,work}` 均在。`WorkBuddyPatch/install.log` 无新条目（新工具不写那里）。
- 新 UI 噪声（5.14.1 官方自带）：「正在下载连接器 腾讯会议…」、「腾讯文档/ima/乐享移到资料库了」toast、左下「图片编辑功能上线」卡片、侧栏「发现应用」「BETA」；白底「WorkBuddy 修复 / 正在后台运行」窗来自 RepairApp。
- 需跟着改的两处：
  1. `internal/variant/detect.go` 的 `fill()` 只认 `<exeDir>/resources`；launcher 在根目录 → `ResourcesDir` 不存在，`/api/update/inspect` 报 `resources\app.asar: cannot find the path`。要么优先用 `versions/<ver>` 下的 exe，要么向上/向下找 `versions/*/resources`。
  2. 当前实例无 CDP（`~/.workbuddy/DevToolsActivePort` 空、各监听口都不是 DevTools）→ 顶栏注入与 theme.css 未挂；需用带 `--remote-debugging-port` 的方式启动 5.14.1。

### 8.1 00:20 更新：兼容改动已做（wbmux.exe 已重编）

- `internal/variant/detect.go`：`Probe` 加 `ReadDir`；`fill()` 经 `versionedApp()` 识别根 launcher + `versions/<ver>/<Exe>-app.exe` 布局（按数字段排序取最新，要求同目录有 `resources/app.asar`）。`wbmux list` 现已认到 `versions\5.14.1\WorkBuddy-app.exe`（build 5d127e7b）。
- `internal/inject/ports.go`：DevToolsActivePort 候选加 `~/.workbuddy/app/session`、`~/.workbuddy-ai/app/session`（5.14.1 实测写 44126，但该端口随后关闭，文件成 stale）。
- `internal/inject/procs_windows.go` + `internal/clientproc/kill_windows.go`：主进程名兼容 `WorkBuddy-app.exe`（`expandClientNames` 展开 `WorkBuddy`/`WorkBuddyAI` 的 `-app` 兄弟名）。
- 待办：① `MUTUALLY_EXCLUSIVE_ENV_GROUPS` 在 5.14.1 `cli/product.json` 缺失 → `wbmux doctor`「配置覆盖机制」失败，切换后端失效；② 运行中的 wbmux gui 是 Downloads 下的旧 1.25.0 构建，需替换为新编译的 `D:/4rchive/Code/wbmux/wbmux.exe` 并重启后，才能用面板「重启客户端」带调试端口拉起 5.14.1 并挂注入/theme.css；③ 弹窗循环 23:55:46–00:05:40 共 18 次 `nonzero-death`，之后自停，触发源未锁定（无服务/计划任务/自启动项）。

### 8.2 00:21 根因（用户发现「刷新 wbmux 就弹 + 账号未登录」）

- 刷新面板会读账号登录态：`credential.execHelperReal` 以 Node 模式启动"客户端主程序"跑解密 helper（`ELECTRON_RUN_AS_NODE=1 <inst.Executable> -e helperJS`）。旧 wbmux 1.25.0 的探测把 `inst.Executable` 认成根目录 `WorkBuddy.exe` —— 5.14.1 里它只是 launcher，无视 `-e`/Node 模式、照常拉起子进程 → 撞单实例 → 子进程非零退出 → RepairApp `--startup-preflight --child-nonzero-exit` 弹「WorkBuddy 修复」；helper 无所获 → 面板账号显示「未登录」。
- 印证：`launcher-audit.log` 新增 `nonzero-death` 于 00:14:56、00:20:32、00:20:40，与刷新时刻吻合。
- 8.1 的 detect 修复正好解决：新 `wbmux.exe` 下 `inst.Executable = versions\5.14.1\WorkBuddy-app.exe`；`ELECTRON_RUN_AS_NODE=1 WorkBuddy-app.exe -e "console.log('node-ok',process.versions.node)"` → `node-ok 22.21.1`；`./wbmux.exe checkin` 读出「今日已签到 100 积分 / 连签 87 天」，期间 `launcher-audit.log` 无新增 → 刷新不再弹窗、账号可读。
- 生效条件：停掉 Downloads 里在跑的旧 wbmux，换 `D:/4rchive/Code/wbmux/wbmux.exe` 重启（该进程同时是本会话模型网关，重启会短暂断流）。

### 8.3 00:35 5.14.1 会剥离调试开关 → 解锁脚本

- `main/index.js` 的 `applyCliCommandLineSwitches()`：`!re.t()&&!l.Q()` 时调 `stripBlockedDebugLaunchArgs()` 剥掉 `--remote-debugging-port/pipe/inspect…` 并 `removeSwitch`；`re.t()` = `isOfficeDevToolsEnabled()` = `isDevToolsEnabled()` 或（非打包 && perf profiling），而 `isDevToolsEnabled()` = `NODE_ENV==='development' || isDevEnvSwitchBuildEnabled()&&…`（后者硬编码 `false`）；`WORKBUDDY_REMOTE_DEBUGGING_PORT` 也只在 `re.t()` 真时生效。被剥的请求改走 `prod-remote-debug2.js`（`127.0.0.1:43321`，本地/内网公钥校验+授权窗），wbmux 用不上。→ 即便直启 `WorkBuddy-app.exe --remote-debugging-port=9222`，5.14.1 的 9222 也不监听。
- 解决：新增 `tools/windows/wb-cdp-unlock.py`（临时副本已验证）：
  - `versions/<ver>/resources/app.asar` 内 `main/index.js`：`!re.t()&&!l.Q()` → `!1/*devunlock*/`（同 15 字节）；
  - 同步 asar 头部该文件 `integrity.hash/blocks[0]`（sha256=文件内容哈希）与 `install-manifest.json` 的 `resources/app.asar` sha256 + `hashesRefreshedAt`；
  - 原文件备份 `D:\4rchive\Backups\WorkBuddy-cdp-unlock\`，`--restore` 还原；二次运行跳过；`--dry-run` 只读。
### 8.4 00:36 解锁导致 Electron asar 完整性失败 → 已还原

- 现象：应用 `wb-cdp-unlock.py` 后启动报 `FATAL electron\shell\common\asar\asar_util.cc:143 Integrity check failed for asar archive (5c1e7066… vs b2c8a2de…)`，RepairApp 弹「WorkBuddy 未在运行」。（脚本末尾打印 `✓` 在 GBK 控制台抛 UnicodeEncodeError，把"已写完"误报成 traceback；已改 UTF-8 输出并在默认模式拒绝写入。）
- 原因：`5c1e7066…` 是**原 asar 头部 sha256**，嵌在 `WorkBuddy-app.exe` 末尾（约 203.4 MB 处）两段 JSON 资源里：`[{"file":"resources\\app.asar","alg":"SHA256","value":"5c1e…"},{"file":"resources\\app.asar","alg":"sha256","value":"5c1e…"}]`（另有 default_app.asar 条目）。Electron 的 EnableEmbeddedAsarIntegrityValidation 会用 exe 内嵌值比对头部哈希；改了 asar 头部（哪怕是同步 file integrity hash）必失败。
- 已还原：`D:\4rchive\Backups\WorkBuddy-cdp-unlock\app.asar.orig` + `install-manifest.json.orig` 拷回；app.asar sha256 回 `4D60C9EF9F6369…FF07274`、manifest 309,623 B，与原始一致。
- 未走通的两条路：
  - 改 exe 内两处 `value` 为新头部哈希（`b2c8a2de…`）+ manifest 的 `WorkBuddy-app.exe` sha256：能过校验但**破坏腾讯 Authenticode 签名**（原为 Valid，DigiCert/腾讯证书），每次升级重打；
  - `NODE_ENV=development` 可绕过剥离（`isDevToolsEnabled()` 只认它），但副作用大：auth 存储路径加 `-dev`（`main/auth-storage-location.js`）、dev-env/扩展/菜单/遥测切到开发态 → 会掉登录，不可取。
- 当前运行实例是 explorer 拉起的解包副本 `~/.wbmux/generated/unpack/WorkBuddy-Setup-5.14.1.47406142/payload/versions/5.14.1/WorkBuddy-app.exe`（pid 33880，原版 asar，无 CDP）。

---

## 9. 2026-12-26 10:50–11:10：回退到 5.13.2 完成，面板已恢复

- **已装回 5.13.2**：`D:/Tools/WorkBuddy/versions/5.13.2/WorkBuddy-app.exe`（build `396a5079`）。
  选 5.13.2 的原因：它仍认 `WORKBUDDY_REMOTE_DEBUGGING_PORT` 与 `--remote-debugging-port`，
  不需要改 asar（也就不会撞 Electron 内嵌哈希校验）；5.14.1 的调试开关剥离问题见 §8.3–§8.4。
- **提示词补丁已重打**：10:52:58 刷新 `install-manifest.json` 的 `hashesRefreshedAt`。
  `workbuddy-prompt.tpl`（33,562 B）及 `welcomemode/{code,design,work}/prompt.tpl` 均含
  `[OUTPUT SHAPE & ROLE DEFINITION]`，`welcomemode/claw/prompt.tpl` 也含 `WorkBuddy引擎v4.2` 标记。
- **切换过程（原 `tools/windows/wrapup-513.ps1`，一次性脚本，2026-12-30 已归档到 `D:\Tools\_Archive\wbmux-wrapup-513\`；计划任务 `wbmux-wrapup-513` 已自删）**：
  10:59 脚本杀掉 5.14.1 进程树（上个会话两次「任务被中断」即由此触发），把 `versions\5.14.1`
  移到 `D:/4rchive/Backups/WorkBuddy-5.14.1-versiondir`（`versions\` 下现只剩 `5.13.2`），
  带 `WORKBUDDY_REMOTE_DEBUGGING_PORT=9222` + `--user-data-dir=...\.workbuddy\app` +
  `--remote-debugging-port=9222` 启动 5.13.2，随后执行 `wbmux.exe inject --cdp 9222` 成功。
- **当前运行态（11:10 核实）**：
  - 客户端主进程：`WorkBuddy-app.exe`（pid 32732），CDP `127.0.0.1:9222` 正常监听（`WorkBuddy/5.13.2 Electron/37.10.3`），顶栏胶囊已出现（指向 `http://127.0.0.1:35999/embed`）。
  - wbmux 进程：已是新编译的 `D:/4rchive/Code/wbmux/wbmux.exe`（pid 27096），`variant` 已把宿主识别为 `versions\5.13.2\WorkBuddy-app.exe`，刷新面板不再弹 RepairApp、账号签到正常（`checkin` 已实测）。
  - `go test ./internal/variant ./internal/inject ./internal/clientproc` 全过；上述兼容改动尚未 commit。
- **`doctor`「配置覆盖机制」误报已修**：5.13.2 bundle 中 `MUTUALLY_EXCLUSIVE_ENV_GROUPS` 计数为 0（被内联），
  但 `ACC_PRODUCT_CONFIG_PATH` 与 `productConfigPathEnv` 均在，`EnvProductProvider` 仍读取路径文件；
  已把 `doctor.go` 第二标记改为 `productConfigPathEnv`（5.8.3 取证串里也有它）。**注意：正在运行的
  `wbmux.exe`（pid 27096）仍是改前编译的，它同时承担当前会话的模型网关，未为改 doctor 重启它；
  下次自然重启 wbmux 时先 `go build -o wbmux.exe ./cmd/wbmux` 换新即可。**
- **以后重启客户端的注意事项**：直接点根目录 `WorkBuddy.exe`（launcher）不会带调试端口，胶囊会消失。
  需带 CDP 时用 `tools/windows/restart-workbuddy-cdp.ps1`（已适配 `versions\<ver>\WorkBuddy-app.exe`
  并会同时设 `WORKBUDDY_REMOTE_DEBUGGING_PORT` 环境变量与命令行参数），或在带 CDP 会话里操作。

---

## 10. 2026-12-26 19:00：5.13.2 上「禁止自动更新」失效的原因与修复

### 10.1 原因（实测磁盘 + 客户端 update 日志）

5.13.2 的更新器换成了版本化 ZIP 通道（`main/update-service.win32.js`），与 5.8.3 不同：

- 缓存根从 `%TEMP%\workbuddy-update-x64` 改为 `%TEMP%\workbuddy-update-<arch>-<sanitized applicationName>`
  → 实测 `C:/Users/36230/AppData/Local/Temp/workbuddy-update-x64-workbuddy/versioned-x64/WorkBuddy-Versioned-5.14.1.47406142.zip`（630,914,048 B，12-26 12:08）。
- 解包目标是 `<安装根>\versions\5.14.1` + `versions\.5.14.1.stub`，并写 `activation.record`（状态 `pending`，target 5.14.1 / prev 5.13.2）。
- `startupForceAutoUpdate=false` 只控制 `runStartupForceAutoUpdate` 的启动静默决策（日志已确认 `enabled=false source=user-setting`），
  但 5.13.2 还有两条不受它控制的自动路径（`main-bootstrap.js`）：
  - 启动 30 秒后 `checkForUpdates()`（Initial update check）；
  - 每 3600 秒 `checkForUpdates()` + `checkForceUpgrade()`（Periodic update check）；
  - 另加 constructor 里的 `restoreVersionedUpdate()`（缓存记录匹配 feed 就直接 `ready`）。
- wbmux 的 `DefaultUpdatePaths()` 只列了旧名 4 个路径 → 新缓存目录从未被锁，zip 留着；`versions\5.14.1` 已发布在盘上，
  客户端 `checkVersionedUpdate` 看到 `version-already-published` 直接 `State changed: ready`（"新版本已就绪 V5.14.1"）。

### 10.2 修复（wbmux）

- `internal/autoupdate/autoupdate.go`：`DefaultUpdatePaths()` 增加 `%TEMP%\workbuddy-update-{x64,arm64,ia32}-{workbuddy,workbuddyai,workbuddy-ai}` 并 glob `workbuddy-update-*-*`；`LockDownloadPaths` 不再吞目录清理/写占位失败（返回 error）。
- `internal/autoupdate/versioned.go`（新增）：`NewerVersionedResidues` / `QuarantineNewerVersioned` —— 把比当前版本更高的 `versions\<ver>`、`.stub` 移到 `<安装根>\.wbmux-quarantine\<时间戳>\`，并把指向被隔离版本的 `pending` `activation.record` 改名为 `activation.record.wbmux-quarantined`（原文件备份到隔离目录）。
- `internal/webui/clientupdatepage.go`：开启策略时调用上述隔离；`versionedLayouts` 只信 `hostExe`（不用 Detect，因其会选 versions 里数字最大的目录）；结果增加 `residue/quarantined`。
- 文案：index.html / 05-tools.js 去掉写死的 "(5.8.3 稳定受保护)"，说明覆盖 5.13+ 版本化缓存与残留隔离。
- 测试：`internal/autoupdate/versioned_test.go` 新增；webui 测试设置 `TEMP`/`TMP` 隔离，避免 `LockDownloadPaths()` 误伤真实临时目录。

### 10.3 本机已执行（2026-12-26 19:06）

- 锁 15 个更新缓存路径（含新 `workbuddy-update-x64-workbuddy`，原 630 MB zip 已清掉、替换为只读 0 字节占位）。
- 隔离到 `D:/Tools/WorkBuddy/.wbmux-quarantine/20261226-190608/`：`5.14.1\`、`.5.14.1.stub\`、`activation.record.orig`；
  根目录 `activation.record` 已改名为 `activation.record.wbmux-quarantined`。
- `versions\` 现只剩 `5.13.2`；`workbuddy-update-x64-workbuddy` 占位文件上 Node `mkdirSync(recursive)` 抛 `EEXIST`。
- 回退：把隔离目录里的两项搬回 `versions\`、`activation.record.wbmux-quarantined` 改名回 `activation.record`。
- 注意：运行中的 `wbmux.exe`（pid 36548）是改前构建；重新 `go build -o wbmux.exe ./cmd/wbmux` 需先退出它（当前会话模型网关）。

### 10.4 2026-12-27 11:22：隔离 pending 记录后点通知报「应用无法安全启动」

- 现象：任务完成弹窗点通知（`WorkBuddy.exe "workbuddy://task-notification/?sessionId=..."`）弹出
  「应用无法安全启动，安装可能已损坏」。根因：§10.3 把 `activation.record` 改名为
  `activation.record.wbmux-quarantined` 后没有补新记录；5.13+ launcher 启动前必须读到
  `activation.record`（缺失即 `record-read-failed`，直接报安装损坏）。
- 记录格式（取自 5.13.2 `app.asar` 的 `ActivationRecordCodec`，必须逐字节规范）：
  `WB-ACTIVATION-1\n<revision>\nhealthy\n<active>\n-\n0\n`（pending 时为
  `pending\n<active>\n<previous>\n<attempts>`，healthy 的第 5 行固定 `-`、第 6 行固定 `0`）。
- 修复：`internal/autoupdate/versioned.go` 新增 `HealthyActivationRecord` / `EnsureHealthyActivationRecord`；
  `QuarantineNewerVersioned` 停用 pending 记录后原位补写指向当前版本（沿用原 revision）的 healthy 记录；
  `applyClientUpdatePolicy` 开启策略时对每个版本化安装调用 Ensure（覆盖记录已缺失的存量状态）。
  本机已手工写入 `D:/Tools/WorkBuddy/activation.record`（`WB-ACTIVATION-1 / 4 / healthy / 5.13.2 / - / 0`）。
- 验证：清掉 `ELECTRON_RUN_AS_NODE`（agent shell 自带，会令客户端以 Node 模式退出 1，属测试环境干扰）后
  `WorkBuddy.exe "workbuddy://task-notification/?sessionId=..."` → launcher `outcome=forwarded`、
  `child-exited exitCode=0`、客户端日志 `[TaskStatusNotifier] notification activated session=...`。

### 10.5 2026-12-27 12:40：v1.26.1 补齐两处 P0

- `internal/variant/detect.go`：`versionedApp()` 先读 `activation.record` 里 healthy 的 active 版本，
  再回退到"版本号最大"；避免 `versions\` 滞留 5.14.1 时把 5.13.2 实际在用的安装指错。
  `Probe` 的 `Getenv`/`ReadFile` 改为零值安全（nil 时分别返回空串 / 走 `os.ReadFile`）。
  `tools/windows/restart-workbuddy-cdp.ps1` 的 `Resolve-VersionedExe` 同步优先读 healthy 记录。
- `internal/webui/clientupdatepage.go`：`versionedLayouts()` 在 `hostExe` 为空或指向根目录启动器时，
  回退用 `variant.Resolve` 解析出 `versions\<版本>\WorkBuddy-app.exe`；新用户默认状态也能隔离残留、补 healthy 记录。
- 测试：`TestDetectVersionedLayoutPrefersActivationRecord`、`TestVersionedLayoutsFallbackWithoutHostExe`。
