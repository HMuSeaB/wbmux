# 国际版每日签到：社区适配汇总与协议参考

> 整理时间：2026-12-21（wbmux v1.24.0 发布当天）。信息来自 GitHub 上各项目的 PR /
> Release 与本机实测；以后官方改协议时，这份清单可以当作"谁已经适配、去哪里抄作业"的索引。
> 复核命令见文末。

## 背景与规则变化

- 国际版（WorkBuddy AI，`www.workbuddy.ai`）在 2026-12 下线了旧的「网页每日活跃
  T+1 发 30 积分」，桌面端 5.12.5 起正式开放静态**每日签到领积分**，不再需要
  模拟活跃对话。
- 每日积分按档位：**Free 25 / Pro 50 / Pro+ 100 / Ultra 200**。
- 当月累计签到 **3 / 7 / 14 天**另有额外奖励（实测 `milestones`：+50 / +50 / +100）。
- 积分当月有效、次月 1 日清零。
- 社区适配集中在 **2026-12-16 ~ 12-19** 这几天。

## 协议汇总（抓包 + 本机实测）

### 接口

```
POST https://www.workbuddy.ai/v2/billing/meter/checkin-activity-status   查询（幂等，body {}）
POST https://www.workbuddy.ai/v2/billing/meter/daily-checkin             领取（body {}）
```

- 部分灰度环境 `/v2` 前缀会 404，回退到不带 `/v2` 的同一路径：
  `https://www.workbuddy.ai/billing/meter/checkin-activity-status` /
  `https://www.workbuddy.ai/billing/meter/daily-checkin`（来自参考实现；本机未复现 404）。
- 新签到积分包商品码：`TCACA_code_053_E7ena9i4Ov`。

### 请求头（抓包 WorkBuddyAI 5.12.5）

| 头 | 值 |
| --- | --- |
| `Authorization` | `Bearer <accessToken>` |
| `X-User-Id` | 账号 UID |
| `X-Domain` | `www.workbuddy.ai` |
| `X-Device-Token` | 客户端**同进程**生成的指纹令牌；跨进程伪造会 403 `code=10085`，wbmux 侧不发送 |
| `User-Agent` | `WorkBuddyAI/5.12.5 workbuddy-ai/5.12.5 Chrome/138.0.7204.251 Electron/37.10.3` |
| `X-Client-Version` | `5.12.5` |
| `X-Client-Platform` | `windows`（按平台） |
| `X-Client-Product` | `workbuddy-ai` |
| `X-Request-ID` | 32 位 hex |

实测备注（2026-12-21 本机）：只带 `Authorization` + `X-User-Id` + 任意 UA 也能查/领成功；
但按桌面端形态补齐更稳。不要伪造 `X-Device-Token`。

### 回包字段

状态 `data`（实测）：

```json
{
  "active": true,
  "today_checked_in": false,
  "daily_credit": 25,
  "today_credit": 25,
  "total_credits": 0,
  "cumulative_days": 0,
  "streak_days": 0,
  "checkin_dates": [],
  "start_time": "2026-12-10 00:00:00",
  "end_time": "2026-12-31 23:59:59",
  "milestones": [
    { "days": 3, "type": "cumulative", "credit": 50, "claimed": false },
    { "days": 7, "type": "cumulative", "credit": 50, "claimed": false },
    { "days": 14, "type": "cumulative", "credit": 100, "claimed": false }
  ],
  "bonus_credit": 0,
  "tomorrow_credit": 0,
  "recommendation": { "plan_label": "Pro+", "credits": 3400 }
}
```

领取 `data`（实测成功）：

```json
{
  "credit": 25,
  "daily_credit": 25,
  "bonus_credit": 0,
  "streak_days": 1,
  "cumulative_days": 1,
  "is_streak_day": false,
  "server_time": "2026-12-21 11:42:27",
  "tomorrow_credit": 25
}
```

`credit` 为本次合计（= `daily_credit` + `bonus_credit`）；个别版本只给后两者，解析时兜底相加。

### 业务码

| 码 | 含义 | 处理 |
| --- | --- | --- |
| `10001`（实测）/ `1001` | 今天已签到，请明天再来（实测 `HTTP 400`） | 当正常结果（幂等），不报错 |
| `1003` / `12302` | 活动未开 / 活动未开始 | 视为 `active=false`，不领 |
| `11140` | 风控 | 如实报错，不要重试轰炸 |
| `11-128` | 渠道/指纹被拒 | 如实报错 |
| `11133` | 模型供应商参数拒绝；jin66god 的面板对"同号偶发 11133"重试一次 | 仅作参考，签到本身用不到 |

## 已适配的项目（可复用参考）

| 项目 | 时间 / 状态 | 可参考的点 |
| --- | --- | --- |
| [ProvidersPlugin/Agent2Providers #102](https://github.com/ProvidersPlugin/Agent2Providers/pull/102) | 2026-12-19 已合并（workbuddy-intl 插件 0.1.8）；关联 [aimod-cc/Agent2API #985](https://github.com/aimod-cc/Agent2API/issues/985) | 适配国际版 5.12.5 每日签到接口与**新签到积分包**；改动文件 `wasm/workbuddy-intl/src/activity/billing.rs`、`billing/commodity.rs`、`billing/resources.rs`、`endpoints.rs` |
| [ithtelab/workbuddy-manager #541](https://github.com/ithtelab/workbuddy-manager/pull/541) | 2026-12-18，OPEN（**信息最全**） | 抓包 5.12.5、设备头/UA、批量签到节奏（5–15 秒随机间隔）、安全加固；`dev/upstream-patches/0082-global-daily-checkin.patch`、`0083-checkin-safety-hardening.patch`、`server/services/tencent.py`、`taskpacing.py`、`realm.py` |
| [ayeaaaa/mix2api #90](https://github.com/ayeaaaa/mix2api/pull/90) | 2026-12-17 已合并（对齐 workbuddy2api-hub #154） | Go 实现 + 契约测试：`internal/providers/workbuddy/checkin.go`、`intl_checkin_test.go`、`jobs.go`（定时/自动签到）、`tests/contract/testdata/workbuddy_checkin.golden.json` |
| [niyouqianma/workbuddy2api-hub #154](https://github.com/niyouqianma/workbuddy2api-hub/pull/154) | 2026-12-16，CLOSED（v2.7.5 起支持 intl daily-checkin） | Python 调度：`backend/wb_scheduler.py`、`wb_accounts.py`、`docs/CHANGELOG.md` |
| [jin66god/workbuddy2api-panel v1.28.21](https://github.com/jin66god/workbuddy2api-panel/releases/tag/v1.28.21) | 2026-12-18 发布 | Release 说明：国际版签到 2026-12-16 开放（每日 25 积分）；单号签到不再按 realm 提前跳过，国际与国内同一条 `DailyCheckin` 链路；自动排程"先查活动状态，仅 active 且未签才签" |
| [misakano7545/workbuddy2api-panel](https://github.com/misakano7545/workbuddy2api-panel) | 2026-10-29 起；近期仍在更新（2026-12-21） | `internal/scheduler/checkin_global.go`（先查状态、active 且未签才领）、`internal/upstream/checkin_activity.go`、`checkin_receipt.go`、`internal/panel/checkin_realm_test.go` |
| [NextAgentX/qoder-trae-workbuddy-switch #311](https://github.com/NextAgentX/qoder-trae-workbuddy-switch/issues/311) | 2026-12-18，OPEN | Feature request：「workbuddy 国际版加入自动签到」 |
| [magicapple123/workbuddy-shift #119](https://github.com/magicapple123/workbuddy-shift/issues/119) | 2026-12-18，OPEN | Feature request：「支持 WorkBuddy AI 国际版每日签到」 |

### 没跟上 / 不做的

- [L0NE-6/WorkBuddy-Daily](https://github.com/L0NE-6/WorkBuddy-Daily)（881 star，最常用的
  国际版脚本）：最后 push 2026-12-15，仍是旧的「探测活动 → 领奖 → 活跃上报 → 网页会话」
  链路，尚未适配新签到。
- [dingminhua/dsh-connect-workbuddy #462](https://github.com/dingminhua/dsh-connect-workbuddy/issues/462)：
  CLOSED，**NOT_PLANNED**，以合规为由不做国际版签到。

## wbmux 对应实现（本仓库）

| 位置 | 内容 |
| --- | --- |
| `internal/checkin/checkin.go` | 协议与字段解析、国际侧请求头/UA/`{}` body、业务码 `10001/1001` 与 `1003/12302`、`/v2` 404 回退、国际侧单账号凭据回退账号池 |
| `internal/multicheckin/multicheckin.go` | 多账号查询 / 领取 / 自动领（国内 + 国际） |
| `cmd/wbmux/cmd_checkin.go` | CLI：`wbmux checkin [claim] [--all] [--host cn\|intl] [--json]` |
| `internal/webui/checkinpage.go`、`multicheckinpage.go` | `/api/checkin*` 接口 |
| `internal/webui/assets/index.html`、`assets/js/05-tools.js` | 签到页与多账号列表（国际账号勾选/状态/本月累计） |
| `docs/EVIDENCE.md`「国际侧签到（2026-12-21 本机实测）」 | 实测证据与请求/回包记录 |
| `internal/checkin/checkin_test.go`、`checkin_live_test.go`、`internal/multicheckin/multicheckin_test.go`、`internal/webui/multicheckinpage_test.go` | 单元测试与联调用例（`WBMUX_LIVE_PROBE=1 go test ./internal/checkin/ -run Live -v`） |

## 复核命令（需要 `gh` 已登录）

```bash
gh pr view 102 -R ProvidersPlugin/Agent2Providers --json title,state,mergedAt,url,files
gh pr view 541 -R ithtelab/workbuddy-manager --json title,state,updatedAt,url,files
gh pr view 90  -R ayeaaaa/mix2api --json title,state,mergedAt,url,files
gh pr view 154 -R niyouqianma/workbuddy2api-hub --json title,state,updatedAt,url
gh release view v1.28.21 -R jin66god/workbuddy2api-panel --json body,publishedAt,url
gh api repos/misakano7545/workbuddy2api-panel/contents/internal/scheduler/checkin_global.go --jq .html_url
gh api repos/L0NE-6/WorkBuddy-Daily --jq '{stars:.stargazers_count,pushed:.pushed_at}'
gh issue view 311 -R NextAgentX/qoder-trae-workbuddy-switch --json title,state,url
gh issue view 119 -R magicapple123/workbuddy-shift --json title,state,url
gh issue view 462 -R dingminhua/dsh-connect-workbuddy --json title,state,url
```
