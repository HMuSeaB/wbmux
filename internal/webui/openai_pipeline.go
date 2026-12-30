package webui

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/gatewayaudit"
	"github.com/HMuSeaB/wbmux/internal/modelradar"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// chatPipeline 封装一次聊天转发请求的生命周期与重试管道。
// 将鉴权刷新、14003 算力防抖、429 故障转移和自适应瘦身等各分支解耦为独立的策略方法。
//
// 计费安全原则：传输层异常（EOF / connection reset / 响应头超时）绝不自动重发，
// 因为「客户端未收到字节」不能证明上游未接收/未计费；仅当收到上游明确未扣费的
// HTTP 状态码（401 鉴权拒绝、429 频控/14003 算力繁忙、402 额度不足、413 包体过大）时才触发对应策略。
type chatPipeline struct {
	s       *Server
	w       http.ResponseWriter
	req     *http.Request
	rawBody []byte
	route   upstreamRoute
	up      upstreamRequest
	started time.Time

	accID   string
	accName string

	modelBusyRetries int
	modelBusyDelays  []string
}

func (p *chatPipeline) targetSide() variant.ID {
	if p.route.AccountRoute {
		if p.route.AccountSide == variant.CN {
			return variant.CN
		}
		return variant.Intl
	}
	if p.route.TargetVariant == variant.CN {
		return variant.CN
	}
	return variant.Intl
}

func newChatPipeline(s *Server, w http.ResponseWriter, req *http.Request, rawBody []byte, route upstreamRoute, up upstreamRequest, started time.Time) *chatPipeline {
	accID := req.Header.Get("X-User-Id")
	accName := route.Label
	if route.AccountRoute {
		accName = route.Label
		if acc, err := credential.FindAccount(s.probe(), route.AccountSide, route.AccountID); err == nil && acc != nil {
			if acc.Nickname != "" {
				accName = acc.Nickname
			} else if acc.UID != "" {
				accName = acc.UID
			}
		}
	} else if route.Provider == nil {
		side := route.TargetVariant
		if side != variant.CN {
			side = variant.Intl
			accName = "国际账号"
		} else {
			accName = "国内账号"
		}
		if accs, err := credential.ListAccounts(s.probe(), side); err == nil {
			for _, a := range accs {
				if a.UID == accID || (accID == "" && a.Active) {
					if a.Nickname != "" {
						accName = a.Nickname
					} else if a.UID != "" {
						accName = a.UID
					}
					break
				}
			}
		}
	}
	return &chatPipeline{
		s:       s,
		w:       w,
		req:     req,
		rawBody: rawBody,
		route:   route,
		up:      up,
		started: started,
		accID:   accID,
		accName: accName,
	}
}

func (p *chatPipeline) recordAudit(statusCode int, m chatMetrics, failover bool, errMsg string) {
	pTok := m.promptTokens
	cTok := m.completionTokens
	if pTok == 0 && len(p.rawBody) > 0 {
		pTok = len(p.rawBody) / 3
		if pTok < 1 {
			pTok = 1
		}
	}
	if cTok == 0 && m.bytesSent > 0 {
		cTok = int(m.bytesSent) / 3
		if cTok < 1 {
			cTok = 1
		}
	}
	ttft := m.ttftMs
	if ttft <= 0 && statusCode == http.StatusOK {
		ttft = time.Since(p.started).Milliseconds()
	}
	scale := evaluateContextScale(int64(len(p.rawBody)))
	gatewayaudit.Default().RecordRequest(gatewayaudit.Record{
		ID:                fmt.Sprintf("req-%d", time.Now().UnixNano()),
		Timestamp:         p.started,
		ModelRequested:    p.up.Model,
		ModelMapped:       p.route.Model,
		AccountID:         p.accID,
		AccountMask:       p.accName,
		IsStream:          p.up.ClientStream,
		StatusCode:        statusCode,
		PromptTokens:      pTok,
		CompletionTokens:  cTok,
		TotalTokens:       pTok + cTok,
		TTFTMs:            ttft,
		DurationMs:        time.Since(p.started).Milliseconds(),
		FailoverTriggered: failover,
		ErrorMsg:          errMsg,
		ContextScale:      scale.Level,
		BodyBytes:         int64(len(p.rawBody)),
		ModelBusyRetries:  p.modelBusyRetries,
		RetryDelays:       p.modelBusyDelays,
	})
}

func (p *chatPipeline) deliverSuccess(respBody io.ReadCloser, isFailover bool, customPrefix string) {
	defer respBody.Close()
	p.s.observe(p.route.Model, http.StatusOK, "")
	var m chatMetrics
	if p.up.ClientStream {
		m = p.s.streamChatThrough(p.w, respBody, p.started)
	} else {
		m = p.s.aggregateChat(p.w, respBody, p.started)
	}

	// 流量被动测速：以本次真实流量的实际首字延迟 TTFT 更新雷达快照
	ttft := m.ttftMs
	if ttft <= 0 {
		ttft = time.Since(p.started).Milliseconds()
	}
	radar := modelradar.Default()
	rec, _ := radar.GetRecord(p.route.Model)
	rec.Model = p.route.Model
	rec.StatusCode = http.StatusOK
	rec.TTFTMs = ttft
	rec.ErrorMsg = ""
	rec.IsRateLimited = false
	if ttft < 800 {
		rec.Status = modelradar.StatusFast
	} else if ttft <= 2500 {
		rec.Status = modelradar.StatusNormal
	} else {
		rec.Status = modelradar.StatusSlow
	}
	rec.CheckedAt = time.Now()
	radar.SetRecord(rec)

	p.recordAudit(http.StatusOK, m, isFailover, "")
	p.s.note(ProxyLogEntry{
		Level:  "ok",
		Model:  p.route.Model,
		Tools:  p.up.Tools,
		Stream: p.up.ClientStream,
		MS:     time.Since(p.started).Milliseconds(),
		Text: fmt.Sprintf("%s model=%s 经%s 回给客户端 %s 用时 %s",
			customPrefix, p.route.Model, p.route.Label,
			describeBytes(m.bytesSent), time.Since(p.started).Round(time.Millisecond)),
	})
}

func (p *chatPipeline) retryWithBody(customBody []byte, token, uid string) (*http.Response, error) {
	reqRetry, errReq := http.NewRequestWithContext(p.req.Context(), "POST", p.route.Endpoint, bytes.NewReader(customBody))
	if errReq != nil {
		return nil, errReq
	}
	for k, v := range p.req.Header {
		reqRetry.Header[k] = v
	}
	reqRetry.Header.Del("Content-Length")
	reqRetry.ContentLength = int64(len(customBody))
	if token != "" {
		reqRetry.Header.Set("Authorization", "Bearer "+token)
	}
	if uid != "" {
		reqRetry.Header.Set("X-User-Id", uid)
	}
	return sendBillablePost(reqRetry)
}

func (p *chatPipeline) retryOnce(token, uid string) (*http.Response, error) {
	return p.retryWithBody(p.rawBody, token, uid)
}

// retryAfterAuthFailure returns the actual final attempt, including a non-2xx
// response or a transport error. A false attempted flag leaves the original 401.
func (p *chatPipeline) retryAfterAuthFailure(resp *http.Response) (retried *http.Response, err error, attempted bool) {
	if resp.StatusCode != http.StatusUnauthorized || p.route.Provider != nil {
		return nil, nil, false
	}
	side := p.targetSide()
	id := p.route.AccountID
	uid := p.req.Header.Get("X-User-Id")
	if uid == "" {
		return nil, nil, false
	}
	if p.route.AccountRoute {
		if id == "" || side != p.route.AccountSide || side != p.route.TargetVariant {
			return nil, nil, false
		}
	} else {
		current, findErr := credential.FindActiveAccount(nil, side)
		if findErr != nil || current == nil || current.UID != uid {
			return nil, nil, false
		}
		id = current.ID
	}
	refresh := p.s.chatRefreshAccountFn
	if refresh == nil {
		refresh = credential.RefreshAccount
	}
	newAcc, refreshErr := refresh(p.req.Context(), probeHTTPClient(), p.s.probe(), side, id)
	if refreshErr != nil || newAcc == nil || newAcc.Token == "" || newAcc.ID != id || (newAcc.Side != "" && newAcc.Side != string(side)) || newAcc.UID != uid {
		p.s.note(ProxyLogEntry{Level: "warn", Model: p.route.Model, Text: "未能确认同一账号的刷新结果；不重发请求"})
		return nil, nil, false
	}
	usage.InvalidateLiveCache(side)
	p.s.note(ProxyLogEntry{Level: "info", Model: p.route.Model, Text: "同一账号令牌刷新成功；只重试一次"})
	retried, err = p.retryOnce(newAcc.Token, newAcc.UID)
	return retried, err, true
}

// failoverSwitchActive 读取配置：故障转移成功后是否切换并写盘 active 主账号。
// 默认关闭（B 模式，仅本次请求换号）；显式设为 true 时切主账号（A 模式）。
func (p *chatPipeline) failoverSwitchActive() bool {
	cfg, err := config.Load()
	if err != nil {
		return false
	}
	return config.FailoverSwitchActiveOn(cfg)
}

// tryFailover 在遭遇 429/402 且非算力繁忙时触发多国际账号故障转移。
//
// B 模式（默认）：FailoverToNextRequestOnly 只对本次请求换号并在内存记冷却，
// 不改 vault 的 active 主账号；
// A 模式（failoverSwitchActive=true）：FailoverToNext 会把新账号激活为主账号并写盘。
// 单账号、国内后端、账号路由（wbmux-acct-）与自备提供方都不触发。
func (p *chatPipeline) tryFailover(resp *http.Response, body []byte) bool {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusPaymentRequired {
		return false
	}
	if p.route.Provider != nil || p.route.AccountRoute || p.targetSide() != variant.Intl {
		return false
	}
	// 14003 算力繁忙不是账号额度问题，换号无意义。
	if strings.Contains(string(body), "14003") || strings.Contains(strings.ToLower(string(body)), "model busy") {
		return false
	}

	accs, err := credential.ListAccounts(p.s.probe(), variant.Intl)
	if err != nil || len(accs) <= 1 {
		return false
	}
	currentFailedID := ""
	for _, a := range accs {
		if a.Active {
			currentFailedID = a.ID
			break
		}
	}
	if currentFailedID == "" {
		return false
	}

	ft := credential.GetDefaultFailoverTracker()
	switchActive := p.failoverSwitchActive()
	for attempt := 0; attempt < len(accs)-1 && attempt < 3; attempt++ {
		var nextAcc *credential.Account
		var errFailover error
		if switchActive {
			nextAcc, errFailover = ft.FailoverToNext(p.s.probe(), variant.Intl, currentFailedID, credential.DefaultCooldownDuration)
		} else {
			nextAcc, errFailover = ft.FailoverToNextRequestOnly(p.s.probe(), variant.Intl, currentFailedID, credential.DefaultCooldownDuration)
		}
		if errFailover != nil || nextAcc == nil || nextAcc.Token == "" {
			if errFailover != nil {
				p.s.note(ProxyLogEntry{Level: "warn", Model: p.route.Model, Text: "账号故障转移未能继续：" + compactError(errFailover.Error())})
			}
			break
		}
		name := nextAcc.Nickname
		if name == "" {
			name = nextAcc.UID
		}
		modeNote := "并切换为主账号"
		if !switchActive {
			modeNote = "仅本次请求，不改主账号"
		}
		p.s.note(ProxyLogEntry{
			Level: "warn",
			Model: p.route.Model,
			Text: fmt.Sprintf("上游 HTTP %d 账号限流/配额不足，自动故障转移至备用账号：%s (%s)，%s 并重发（第 %d 次重试）",
				resp.StatusCode, name, nextAcc.UID, modeNote, attempt+1),
		})
		usage.InvalidateLiveCache(variant.Intl)
		respRetry, errRetry := p.retryOnce(nextAcc.Token, nextAcc.UID)
		if errRetry != nil {
			break
		}
		if respRetry.StatusCode == http.StatusOK {
			p.accName = name
			p.accID = nextAcc.UID
			prefix := fmt.Sprintf("故障转移重发成功 (账号: %s)", name)
			if !switchActive {
				prefix = fmt.Sprintf("故障转移重发成功 (本次账号: %s，未切换主账号)", name)
			}
			p.deliverSuccess(respRetry.Body, true, prefix)
			return true
		}
		if respRetry.StatusCode == http.StatusTooManyRequests || respRetry.StatusCode == http.StatusPaymentRequired {
			_ = respRetry.Body.Close()
			currentFailedID = nextAcc.ID
			continue
		}
		_ = respRetry.Body.Close()
		break
	}
	return false
}

// tryAdaptiveSlimming 在上游明确准入拒载（413）且正文超大时触发自适应兜底瘦身重发。
// 不在模糊的 5xx 超时上触发，防止上游已受理计费后被重复扣费。
func (p *chatPipeline) tryAdaptiveSlimming(resp *http.Response) bool {
	if resp.StatusCode != http.StatusRequestEntityTooLarge || int64(len(p.rawBody)) < DefaultSlimmingThreshold {
		return false
	}

	slimBody, slimmed, bLen, aLen := slimLargeChatBody(p.rawBody, DefaultSlimmingThreshold)
	if !slimmed {
		return false
	}

	ratio := (1.0 - float64(aLen)/float64(bLen)) * 100
	p.s.note(ProxyLogEntry{
		Level: "warn",
		Model: p.route.Model,
		Text: fmt.Sprintf("⚡ 上游算力拒载，网关自适应智能瘦身就地救援：%s → %s (瘦身率 %.1f%%)，正在快速重发...",
			describeBytes(bLen), describeBytes(aLen), ratio),
	})
	respSlim, errSlim := p.retryWithBody(slimBody, "", "")
	if errSlim == nil {
		if respSlim.StatusCode == http.StatusOK {
			p.deliverSuccess(respSlim.Body, true, "⚡ 自适应瘦身保底成功")
			return true
		}
		_ = respSlim.Body.Close()
	}
	return false
}

// sendBillablePost 发送可能产生计费的聊天补全 POST：
// 传输层无响应不代表上游未接收，因此禁止重定向跟跳与连接层自动重放请求体。
func sendBillablePost(req *http.Request) (*http.Response, error) {
	client := *probeHTTPClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req.GetBody = nil
	return client.Do(req)
}

func (p *chatPipeline) doUpstreamRequest() (*http.Response, error) {
	return sendBillablePost(p.req)
}

// execute 启动完整的转发与准入级兜底流程。
func (p *chatPipeline) execute() {
	resp, err := p.doUpstreamRequest()
	if err != nil {
		p.deliverTransportError(err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		p.deliverSuccess(resp.Body, false, "转发完成")
		return
	}

	// Keep the original body owned by execute; the second attempt is terminal.
	next, retryErr, attempted := p.retryAfterAuthFailure(resp)
	if attempted {
		if retryErr != nil {
			p.deliverTransportError(retryErr)
			return
		}
		defer func() { _ = next.Body.Close() }()
		resp = next
		if resp.StatusCode == http.StatusOK {
			p.deliverSuccess(resp.Body, false, "账号刷新重试完成")
			return
		}
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	msg := upstreamMessage(body)
	if p.tryFailover(resp, body) {
		return
	}
	if !attempted && p.tryAdaptiveSlimming(resp) {
		return
	}

	if resp.StatusCode == http.StatusUnauthorized && p.route.AccountRoute && !attempted {
		msg = fmt.Sprintf("账号 %s 登录已失效（RefreshToken 无效或已被撤销），请到 wbmux「概览与额度」重新添加/登录该账号", p.route.Label)
	}

	p.s.observe(p.route.Model, resp.StatusCode, msg)
	level, verdict := "bad", "拒绝"
	if resp.StatusCode >= 500 {
		level, verdict = "warn", "上游故障"
	}
	// 上游报错偶尔会把 Authorization 原样回显（"invalid token: eyJ..."）。
	// 日志是要贴进公开 issue 的，这里必须过一遍脱敏再落。
	safeMsg := redactSecretText(cutStr(compactError(msg), 300))
	p.s.note(ProxyLogEntry{
		Level: level, Model: p.route.Model, Tools: p.up.Tools,
		MS: time.Since(p.started).Milliseconds(),
		Text: fmt.Sprintf("被%s%s model=%s 上游 HTTP %d: %s",
			p.route.Label, verdict, p.route.Model, resp.StatusCode, safeMsg),
	})
	p.recordAudit(resp.StatusCode, chatMetrics{}, false, msg)
	writeOpenAIError(p.w, resp.StatusCode, fmt.Sprintf("上游 HTTP %d: %s", resp.StatusCode, msg))
}

func (p *chatPipeline) deliverTransportError(err error) {
	p.s.note(ProxyLogEntry{Level: "bad", Model: p.route.Model, Tools: p.up.Tools, Text: fmt.Sprintf("转发失败 model=%s 经%s：%s", p.route.Model, p.route.Label, redactSecretText(compactError(err.Error())))})
	p.recordAudit(http.StatusBadGateway, chatMetrics{}, false, err.Error())
	writeOpenAIError(p.w, http.StatusBadGateway, "上游请求失败："+redactSecretText(err.Error()))
}
