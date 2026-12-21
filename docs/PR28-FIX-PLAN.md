# PR #28 评审问题修复计划

> 分支：`restore-sim-guardian`（基于 PR #28 头 `af38111`）
> 目标：修正评审中发现的 2 个验收阻断问题和 3 个实现/文案不一致问题，并补充回归测试。
>
> **历史文档（2026-12-21 注）**：PR #28 恢复的「国际模拟活跃」随后因官方
> 2026-12-16 改版下线每日活跃奖励、改为静态每日签到，已在国际版签到落地时
> 移除界面入口与每日自动模拟任务（旧 HTTP 接口保留兼容）。本文中与模拟活跃
> 相关的验收项不再适用，其余（守护器、自动签到）仍然有效。

## 背景

PR #28 恢复了 PR #27 期间被停用的国际模拟活跃、旅行守护器自动打理与自动签到，并保持免费模型探针停用。整体方向和主要编排已可用，但存在以下问题：

1. 定时国际模拟活跃在账号池为空时没有回退到桌面当前国际凭据。
2. 手动选中/单账号模拟在当日已完成后仍会重复发起真实会话。
3. 守护器到站后再次派遣失败被静默吞掉，状态和日志误报成功。
4. “添加国际账号”按钮重复绑定点击监听。
5. 关闭自动签到后，界面启动阶段仍会触发自动签到请求与多账号状态查询，且文案宣称“一次查询都不会发”。

## 修复项

### 1. 定时国际模拟活跃：空账号池回退桌面凭据

- 抽取桌面当前国际凭据的模拟活跃路径（同一把 `ReserveIntlSimAccount("", uid, day, true)` 预留位、成功后标记、失败不落日期）。
- `AutoSimulateIntlAccounts` 在账号池为空时走该回退路径，返回一条可计数的 `intlActiveResult`；无凭据仍返回 `ErrNoIntlCred`。
- `AutoSimulateIntlActive` 复用同一回退实现，避免两套逻辑分叉。
- 验收：账号池为空 + 桌面凭据可用时，定时任务可完成一次模拟并落日期；预留撞车/失败重试/次日重跑语义保持不变。

### 2. 国际模拟活跃：已完成账号禁止重复发起

- `handleIntlActivitySimulate` 无论 `all`、选中账号还是单个 `id`，都按 `skipAlready=true` 执行。
- 已完成账号返回 `skipped="already"`，不再请求凭据、模型清单或发送真实会话。
- 验收：手动选中账号成功后，再次选中同一账号或全部模拟均跳过；并发撞车仍只发一次。

### 3. 守护器：到站再次派遣失败如实记录

- 到站收割成功后再次 `DepartTravel` 失败时，不再写入 `harvest_and_depart` 成功动作。
- 记录 `LastError` / 失败动作明细，通过 `OnNote` 报错，并缩短下一轮重试间隔。
- 验收：派遣失败时 `TotalHarvests` 仍计入已完成的收割，但 `LastError` 非空、不提示“已再次启程”，下一轮可重试。

### 4. 前端：移除重复的国际账号添加监听

- 删除 `internal/webui/assets/js/09-app.js` 中后加的重复 `btn-intl-active-add-account` 点击监听，只保留原有的一处。

### 5. 自动签到：关闭时启动阶段零自动请求 + 文案对齐

- 启动时先读取 `/api/checkin/auto-toggle`（本地配置，无上游请求）。
- 开关关闭时：不调用 `/api/checkin/auto`、`/api/checkin/accounts/auto`，也不自动拉取 `/api/checkin/accounts`；页面显示“已关闭”说明，仍允许用户通过“刷新状态/刷新”手动只读查看。
- 多账号检查在关闭状态下进入页面不自动查询；手动“刷新”仍可强制只读查询。
- 更新 `index.html` 与 `docs/USAGE.md` 文案，明确：
  - 已签过 / 未开活动 / 查不到状态时不发领取请求；
  - 关闭后启动阶段不自动查询或领取，手动刷新仍可用。

## 涉及文件

- `internal/webui/intl_activity.go`
- `internal/webui/growthpage.go`
- `internal/webui/intl_activity_test.go`
- `internal/webui/growthpage_test.go`
- `internal/growth/guardian.go`
- `internal/growth/guardian_test.go`
- `internal/webui/assets/js/05-tools.js`
- `internal/webui/assets/js/09-app.js`
- `internal/webui/assets/index.html`
- `docs/USAGE.md`

## 测试计划

- `go vet ./...`
- `go test ./...`
- `go test -race ./internal/growth ./internal/usage ./internal/multicheckin ./internal/checkin ./internal/webui`
- 新增/强化用例：
  - 空账号池回退桌面凭据模拟成功并标记；失败不标记、可重试；重复调用跳过。
  - 选中账号成功后再次选中跳过，真实会话计数保持 1。
  - 守护器到站再次派遣失败时记录错误且不报成功。
  - 自动签到关闭时自动入口零上游请求（既有用例回归）。
- 前端资源语法检查（Node 若可用）与关键 JS 改动人工核对。

## 风险与回退

- 回退方式：`git revert` 本次修复提交，或切回 PR #28 头 `af38111`。
- 未改动免费模型探针后端（保持 403）与每日扫荡日期/is-in-flight 核心逻辑。

## 执行结果

- [x] 空账号池回退桌面国际凭据（共用预留位/成功标记/失败重试），新增 `TestAutoSimulateIntlAccountsDesktopFallback`。
- [x] 手动选中/单个账号当日已完成再次点击只跳过，不重发会话；扩展 `TestIntlActivityAccountsMultiAccount`。
- [x] 守护器到站再次派遣失败记录错误、改为失败动作并缩短重试；新增 `TestTravelGuardian_ArrivedDepartFailureRecorded`。
- [x] 移除 `09-app.js` 重复的 `btn-intl-active-add-account` 点击监听。
- [x] 自动签到关闭时启动阶段不再调用自动签到/状态查询接口，手动刷新仍可用；同步 `index.html` 与 `docs/USAGE.md` 文案。
- 验证通过：
  - `go vet ./...`
  - `go test ./...`
  - `go test -race ./internal/growth ./internal/webui -run 'TestTravelGuardian|TestGuardian|TestIntlActivityAccountsMultiAccount|TestAutoSimulateIntlAccountsDesktopFallback|TestHandleGrowthIntlSimulateActive|TestMultiCheckinEndpoints' -count=1`
  - `node --check internal/webui/assets/js/05-tools.js` 与 `node --check internal/webui/assets/js/09-app.js`

## 后续：待真机实测清单

自动化测试只覆盖模拟服务端，以下项目需要真机（自己账号 + 可观察官方响应/日志）确认：

1. **国际模拟活跃**
   - 账号池有多个国际账号时：单选/全选成功一次后再次点击，页面显示跳过且后端无第二次 `/v2/chat/completions`；失败账号不落日期，下一轮定时/手动可重试。
   - 把国际账号池清空但保留桌面客户端登录态：手动「模拟活跃」与每日 8 点后定时任务都能回退桌面凭据并只成功一次。
   - 手动点击与定时任务撞车时只发起一次真实会话；确认没有把限免/付费模型误用到非预期账号的额度。
2. **守护器**
   - 真机观察猫咪到站：自动收割、再次派遣；人为断网/让派遣失败一次，确认状态里出现错误且下一轮重试，不误报“已再次启程”。
   - 跨天扫荡：首轮失败后日期不落盘、下一轮重试成功后才落当日；进程重启后再跑不重复扫荡。
3. **自动签到**
   - 开关默认开：首次启动自动签当前账号及多账号池中未签的国内账号；已签账号不重复领取。
   - 页内关闭后重启/刷新：检查服务端日志确认无 `/api/checkin/auto`、`/api/checkin/accounts/auto`、`/api/checkin/accounts` 自动调用与上游签到请求；手动「刷新状态」「刷新」仍可读状态并手动领取。
   - 开关打开后下次重启恢复自动签到。
4. **回归与边界**
   - 免费探针入口仍返回 403，前端无相关按钮/JS 报错。
   - 国际版/国内版双开与模型路由计费、Token 刷新仍正常（本次未改核心引擎，但恢复路径会读取凭据）。
   - 检查浏览器控制台无 `showTokenImportModal` 重复触发、自动签到说明与按钮状态异常。

## 推送前剩余动作

- [x] 本地修复提交（包含本计划文档）。
- [ ] `git push origin restore-sim-guardian` 并确认 PR #28 更新。
- [ ] 如需，在 PR #28 描述中补一句本次评审修复（空池回退、重复模拟防护、派遣失败记录、重复监听、关闭自动签到零自动请求）。
- [ ] 把上述真机实测结果补到 PR 评论/验证章节。

## 风险与回退

- 回退方式：`git revert` 本次修复提交，或切回 PR #28 头 `af38111`。
- 未改动免费模型探针后端（保持 403）与每日扫荡日期/is-in-flight 核心逻辑。

