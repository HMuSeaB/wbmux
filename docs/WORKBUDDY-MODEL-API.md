# WorkBuddy 国内版 / 国际版 模型请求接口清单

> 整理日期：2026-12-17
> 来源：wbmux 源码（`internal/variant`、`internal/usage/live.go`、`internal/usage/probe.go`、`internal/webui/openai.go`、`internal/webui/growthpage.go`、`internal/telemetry/ua.go`）、两端客户端安装目录（`resources/app.asar`、`resources/app.asar.unpacked/cli/product.json`、`cli/dist/codebuddy-lite-wb.mjs`）以及本机网关实测日志。

---

## 1. 一句话结论

两版 WorkBuddy（国内版 CN / 国际版 Intl）**走的是同一套接口路径**，只是**域名、产品身份头、User-Agent 不同**：

| 项目 | 国内版（CN） | 国际版（Intl） |
|---|---|---|
| 主域名 / Base URL | `https://www.workbuddy.cn` | `https://www.workbuddy.ai` |
| Staging 域名 | `https://staging.workbuddy.cn` | `https://staging-codebuddy.tencent.com` |
| 备用 / 官方端点 | `https://wb.tencentbuddy.com`、`https://copilot.tencent.com`、`https://www.codebuddy.ai` | `https://copilot.tencent.com`、`https://www.codebuddy.ai` |
| 模型配置（模型列表） | `GET https://www.workbuddy.cn/v3/config` | `GET https://www.workbuddy.ai/v3/config` |
| 聊天补全（核心） | `POST https://www.workbuddy.cn/v2/chat/completions` | `POST https://www.workbuddy.ai/v2/chat/completions` |
| `X-Product` | `SaaS` | `workbuddy-ai` |
| `X-Client-Version` | 桌面端版本，如 `5.8.3` | `5.5.2` |
| `User-Agent` | 新版：`WorkBuddy/5.8.3 WorkBuddy/5.8.3 CLI/2.161.0` | 旧 Electron：`Mozilla/5.0 (...) WorkBuddy/5.6.2 Chrome/128.0.6613.186 Electron/32.2.8 Safari/537.36` |
| 客户端数据目录 | `~/.workbuddy` | `~/.workbuddy-ai` |
| AuthID（登录） | `workbuddy-desktop` | `workbuddy-desktop-ai` |
| 产品名 | `WorkBuddy` | `WorkBuddy AI` |

> ⚠️ 关键点：**UA 决定服务端下发哪套模型目录**。国内版必须用新版 `WorkBuddy/<ver> WorkBuddy/<ver> CLI/<ver>` UA 才会拿到当前模型（如 `deepseek-v4.1-flash`、`glm-5.4`、`kimi-k3.1-pro` 等）；用旧 Electron UA 只会拿到已废弃的旧目录（`glm-5.1`、`deepseek-v4-flash` 等）。

---

## 2. 通用请求约定

### 2.1 鉴权

```http
Authorization: Bearer <accessToken>
X-User-Id: <uid>
```

- `accessToken` 来自客户端本地凭据（`~/.workbuddy` 或 `~/.workbuddy-ai` 的认证文件）。
- 所有产品接口都必须同时带 `Authorization` 和 `X-User-Id`，缺一会 401。

### 2.2 公共产品头（所有外发请求）

由 `internal/telemetry/ua.go` 的 `CommonHeaders` 生成：

| Header | 国内版 | 国际版 | 说明 |
|---|---|---|---|
| `User-Agent` | 新版 CLI 形态 | 旧 Electron 形态 | 见上表 |
| `X-Product` | `SaaS` | `workbuddy-ai` | 缺失 `/v3/config` 会失败 |
| `X-Device-Id` | 设备 ID | 设备 ID | `~/.wbmux/device.id` 同源 |
| `X-Client-Version` | `5.8.3`（可覆盖） | `5.5.2` | 可用环境变量 `WBMUX_DESKTOP_VERSION` / `WBMUX_CLI_VERSION` 覆盖 |
| `X-Platform` | `win32` / `darwin` / `linux` | 同左 | 与 Electron `process.platform` 语义一致 |

### 2.3 聊天补全附加头

`POST /v2/chat/completions` 发送时：

```http
Accept: text/event-stream
Content-Type: application/json
```

以及会话 / 追踪身份头（wbmux 转发时透传客户端带来的，缺的补一个）：

- 必需：`X-Conversation-ID`、`X-Session-ID`、`X-Conversation-Request-ID`、`X-Conversation-Message-ID`、`X-Request-ID`、`X-Root-Request-ID`、`X-Trace-ID`
- 可选：`X-Parent-Conversation-ID`、`X-Product-Version`

> 说明：wbmux 网关转发到上游时实际只带 `Authorization`、`X-User-Id`、`X-Product`、`User-Agent` 这几个关键头，再加上客户端带过来的会话身份头（`internal/webui/openai.go` 的 `withIdentityHeaders`）。

---

## 3. 核心接口

### 3.1 模型配置 / 模型列表

```http
GET /v3/config
Host: www.workbuddy.cn   （国际版：www.workbuddy.ai）
Authorization: Bearer <token>
X-User-Id: <uid>
X-Product: SaaS          （国际版：workbuddy-ai）
User-Agent: <对应版本 UA>
X-Device-Id: <device-id>
X-Client-Version: <version>
X-Platform: win32|darwin|linux
```

返回 JSON，wbmux 从中提取：

- `models[]`：模型清单（当前实测：国内版约 62 个、国际版约 31 个）
- `agents[]`：各 agent 可用模型，其中 `agents.cli` 约 20 个
- `modelTiers`：需要更高订阅才能用的模型
- `promos`：限免 / 促销信息（如 `isFreeNow`）

处理规则（`internal/usage/live.go`）：
- 过滤不可选模型：`hy4ctrl`、`hy4dev*`、`codewise-*` 等；
- 兜底接口：`GET /v2/enterprises/personal/models`（`/v3/config` 解析失败时）；
- 历史路径：`/v1/config`（旧版客户端仍兼容）。

模型 ID 直接用于补全请求的 `model` 字段（例如 `deepseek-v4.1-flash`、`glm-5.4`、`kimi-k3.1-pro`、`hy4flash-free`）。

### 3.2 聊天补全（OpenAI 兼容格式 + SSE 流式）

```http
POST /v2/chat/completions
Host: www.workbuddy.cn      （国际版：www.workbuddy.ai）
Authorization: Bearer <token>
X-User-Id: <uid>
X-Product: SaaS             （国际版：workbuddy-ai）
User-Agent: <对应版本 UA>
Accept: text/event-stream
Content-Type: application/json

{
  "model": "deepseek-v4.1-flash",
  "messages": [{"role": "user", "content": "..."}],
  "stream": true,
  "tools": [...]
}
```

- 响应为 SSE（`text/event-stream`）流式输出。
- HTTP/1.1 短连接即可；**实测 H1 短连 / H1 长连 / H2 都能 200**。
- 实测原生请求体在长上下文下可达 530–605 KB。
- 错误处理约定（`internal/webui/openai_pipeline.go`）：
  - `401` → 同一账号刷新 token 后重试一次；
  - `429 / 402`（非 14003 算力繁忙）→ 多国际账号故障转移：默认只对本次请求换号、不改 active 主账号（B 模式）；`config.json` 里设 `"failoverSwitchActive": true` 时同时切换并激活下一个健康备用账号（A 模式）；
  - `14003 Model Busy` / 其它 429 → 不回传换号，原样回传上游错误；
  - `413` 且正文超大 → 自适应瘦身重发；
  - 传输层异常（`EOF`、`connection reset` 等）→ 不自动重发（可能已计费），直接回 502。

> 国际版常见报错 `502 上游请求失败：Post "https://www.workbuddy.ai/v2/chat/completions": EOF` 就是长请求在上游返回响应头前断连，已由传输层重试修复；不是请求格式或域名问题。

### 3.3 多模态相关接口

| 用途 | 方法与路径 |
|---|---|
| 图片生成 | `POST /v2/images/generations` |
| 图片编辑 | `POST /v2/images/edits` |
| 视频生成 | `POST /v2/videos/generations` |
| 视频任务查询 | `GET /v2/videos/tasks` |
| 队列状态 / 取消 | `GET /v2/chat/queue/status`、`POST /v2/chat/queue/cancel` |
| 本地模型请求控制 | `POST /v2/chat/completions/control` |
| VLM 透传（客户端兜底） | `POST https://copilot.tencent.com/v2/chat/completions` |

### 3.4 账号 / 额度 / 配置类接口（客户端使用，供参考）

| 用途 | 方法与路径 |
|---|---|
| 积分包余量 | `POST /billing/meter/get-user-resource-summary` |
| 免费包明细 | `POST /billing/meter/get-user-resource-free-packages` |
| 付费包明细 | `POST /billing/meter/get-user-resource-paid-packages` |
| Token 刷新 | `POST /v2/auth/token/refresh` |
| 产品特性配置 | `GET /v2/feature-flag/api/product-config` |
| 个人企业模型 | `GET /v2/enterprises/personal/models` |
| 云 Agent 配额 | `GET /v2/user/cloudagent/quota` |
| 用户资产配置 | `GET /v2/user-asset/assets/configuration` |
| 搜索 / 语音 / 临时密钥等 | `/agenttool/v1/agentic_search`、`/agenttool/v1/asr`、`/agenttool/v1/tempkey`、`/agenttool/v1/intent/rewrite-embed` |
| 第三方 SDK 自定义模型规范化 | `normalizeChatCompletionsUrl` 统一拼到 `.../chat/completions`（OpenAI 兼容 `/v1/chat/completions`、`/v1/responses`、`/v1/embeddings`、`/v1/completions`） |

---

## 4. wbmux 本地网关接口（对外暴露 + 注入模型）

wbmux 监听 `http://127.0.0.1:59372`：

| 路径 | 说明 |
|---|---|
| `POST /v1/chat/completions` | OpenAI 兼容补全入口，Bearer 令牌鉴权；网关解析账号归属后转发到上游 `/v2/chat/completions` |
| `GET /v1/models` | OpenAI 兼容模型列表 |
| `POST /v1/messages` | 消息转发（Claude/原生格式兼容） |
| `POST /v1/messages/count_tokens` | Token 计数 |
| `POST /v1/search/messages`、`POST /v1/search` | 搜索接口 |
| `/api/*` | 管理 API（需 `X-Wbmux-Token`，值取自 `~/.wbmux/config.json` 的 `guiToken`） |

注入到客户端 `~/.workbuddy/models.json` 的自定义模型条目示例：

```json
{
  "id": "wbmux-acct-cn-<accountID>-deepseek-v4.1-flash",
  "name": "DeepSeek-V4.1-Flash（手机尾号）",
  "url": "http://127.0.0.1:59372/v1/chat/completions",
  "apiKey": "<网关占位 key>",
  "vendor": "Custom",
  "useCustomProtocol": true,
  "supportsToolCall": true,
  "supportsImages": true,
  "supportsReasoning": true,
  "onlyReasoning": true,
  "reasoning": { "canDisableThinking": true, "defaultEffort": "high", "summary": "auto", "supportedEfforts": ["low", "high", "max"] },
  "contextWindow": { "defaultLength": 300000, "supportedLengths": [300000, 600000, 1000000] },
  "maxInputTokens": 1000000,
  "maxOutputTokens": 128000
}
```

`supportsReasoning` / `onlyReasoning` / `reasoning` 取自官方 `/v3/config` 的同名字段，必须照抄：写成 `supportsReasoning: false` 时国内客户端 `configureThinkingSettings()` 会删掉 `modelSettings.reasoning`，请求体不再带 `reasoning_effort` / `reasoning_summary`，DeepSeek-V4.1-Flash 等推理模型就以非思考模式运行——只会机械地循环调用工具、做完也不停（2026-12-18 实测注入条目 63 轮 Bash 循环、`reasoning_tokens` 全为 0；补上后网关返回 `reasoning_content` 与 `reasoning_tokens`）。

网关转发路由规则（`internal/webui/openai.go`）：

- 国内账号 → `https://www.workbuddy.cn/v2/chat/completions`
- 国际账号 → `https://www.workbuddy.ai/v2/chat/completions`
- 第三方 BYOK → 用户配置的自定义 baseURL（OpenAI 兼容）
- 模型名会去掉 `wbmux-acct-...` 前缀后再发给上游。

---

## 5. 两版差异对照（排错用）

| 维度 | 国内版 | 国际版 |
|---|---|---|
| 域名 | `www.workbuddy.cn` | `www.workbuddy.ai` |
| 路径 | `/v3/config`、`/v2/chat/completions` | 完全相同 |
| 身份头 | `X-Product: SaaS` | `X-Product: workbuddy-ai` |
| UA 形态 | 新版 `WorkBuddy/x WorkBuddy/x CLI/y` | 旧 Electron UA |
| 模型数量（实测） | ~62 | ~31 |
| 账号文件 | `~/.wbmux/accounts_cn.json` | `~/.wbmux/accounts_intl.json` |
| 客户端数据目录 | `~/.workbuddy` | `~/.workbuddy-ai` |
| 常见报错 | — | 长请求上游 EOF（已自动重试） |

---

## 6. 验证命令示例

```bash
# 拉取国内版模型配置
curl -sS https://www.workbuddy.cn/v3/config \
  -H "Authorization: Bearer $CN_TOKEN" \
  -H "X-User-Id: $CN_UID" \
  -H "X-Product: SaaS" \
  -H "User-Agent: WorkBuddy/5.8.3 WorkBuddy/5.8.3 CLI/2.161.0" \
  -H "X-Device-Id: $DEVICE_ID" \
  -H "X-Client-Version: 5.8.3" \
  -H "X-Platform: win32"

# 拉取国际版模型配置
curl -sS https://www.workbuddy.ai/v3/config \
  -H "Authorization: Bearer $INTL_TOKEN" \
  -H "X-User-Id: $INTL_UID" \
  -H "X-Product: workbuddy-ai" \
  -H "User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddy/5.6.2 Chrome/128.0.6613.186 Electron/32.2.8 Safari/537.36" \
  -H "X-Device-Id: $DEVICE_ID" \
  -H "X-Client-Version: 5.5.2" \
  -H "X-Platform: win32"

# 最小补全探测（国内 / 国际同理，替换 host）
curl -sS -N https://www.workbuddy.cn/v2/chat/completions \
  -H "Authorization: Bearer $TOKEN" \
  -H "X-User-Id: $UID" \
  -H "X-Product: SaaS" \
  -H "User-Agent: WorkBuddy/5.8.3 WorkBuddy/5.8.3 CLI/2.161.0" \
  -H "Accept: text/event-stream" \
  -H "Content-Type: application/json" \
  -d '{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"stream":true}'
```

---

## 7. 源码 / 产物依据

| 内容 | 位置 |
|---|---|
| CN/Intl 域名与数据目录 | `internal/variant/variant.go` |
| `/v3/config` 拉取与模型解析 | `internal/usage/live.go` |
| 最小补全探测 | `internal/usage/probe.go` |
| 公共头 / UA 生成 | `internal/telemetry/ua.go` |
| 网关路由与 `/v2/chat/completions` 拼接 | `internal/webui/openai.go` |
| 重试流水线 | `internal/webui/openai_pipeline.go` |
| 国内端点获取 | `internal/webui/growthpage.go`（`domesticEndpoint()`） |
| 客户端端点声明 | `<安装目录>/resources/app.asar.unpacked/cli/product.json` |
| 客户端路由表 / 路径常量 | `<安装目录>/resources/app.asar`、`cli/dist/codebuddy-lite-wb.mjs` |
| 网关实测日志 | `~/.wbmux/gui.log`（33 条 `https://www.workbuddy.ai/v2/chat/completions`、2 条 `https://www.workbuddy.cn/v2/chat/completions`） |
