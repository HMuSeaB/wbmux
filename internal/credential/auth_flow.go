package credential

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/netroute"
	"github.com/HMuSeaB/wbmux/internal/telemetry"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

const (
	OfficialAuthDomain   = "www.workbuddy.ai"
	OfficialBaseURL      = "https://www.workbuddy.ai"
	OfficialAuthStateURL = OfficialBaseURL + "/v2/plugin/auth/state?platform=workbuddy-ai"
	OfficialAuthTokenURL = OfficialBaseURL + "/v2/plugin/auth/token"
	OfficialAccountURL   = OfficialBaseURL + "/v2/plugin/account"

	// 国内版官方登录/授权网关（与 WorkBuddy Helper 验证过的国内 CLI 授权链路一致）。
	OfficialCNBaseURL = "https://copilot.tencent.com"
	OfficialCNDomain  = "copilot.tencent.com"
	OfficialCNOrigin  = "https://www.codebuddy.cn"

	// CodeLoginPending 官方定义的正在登录中错误码
	CodeLoginPending = 11217

	// DefaultFlowTimeout 单次登录流程最长等待时间（5分钟）
	DefaultFlowTimeout = 5 * time.Minute
)

// LoginFlow 代表一个处于生命周期内的拟真登录会话
type LoginFlow struct {
	State     string    `json:"state"`
	AuthURL   string    `json:"authUrl"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	// Side 是这次登录写入的档位（cn / intl）。
	Side variant.ID `json:"side,omitempty"`
	// Activate 表示登录成功后是否把该账号设为当前活跃账号。
	Activate bool `json:"-"`
}

// FlowPollResult 代表轮询登录的结果
type FlowPollResult struct {
	Status   string           `json:"status"` // "pending", "success", "expired", "failed"
	Message  string           `json:"message,omitempty"`
	Account  *RedactedAccount `json:"account,omitempty"`
	Nickname string           `json:"nickname,omitempty"`
	UID      string           `json:"uid,omitempty"`
}

// LoginFlowManager 管理官方拟真登录流程
type LoginFlowManager struct {
	mu        sync.RWMutex
	flows     map[string]*LoginFlow
	client    *http.Client
	probe     *variant.Probe
	baseURL   string
	cnBaseURL string
}

var (
	defaultFlowManager *LoginFlowManager
	flowManagerOnce    sync.Once
)

// GetDefaultFlowManager 获取全局拟真登录管理器单例
func GetDefaultFlowManager(probe *variant.Probe) *LoginFlowManager {
	flowManagerOnce.Do(func() {
		defaultFlowManager = NewLoginFlowManager(probe, nil)
	})
	if probe != nil && defaultFlowManager.probe == nil {
		defaultFlowManager.probe = probe
	}
	return defaultFlowManager
}

// NewLoginFlowManager 创建新的拟真登录管理器
func NewLoginFlowManager(probe *variant.Probe, client *http.Client) *LoginFlowManager {
	if client == nil {
		// 走 netroute：它会在环境变量代理与系统代理之间挑一个探得通的，
		// 都探不通就直连。默认 Transport 只认环境变量，代理进程退出后
		// 会一直卡在"连接被拒绝"上（2026-10-26 实测）。
		client = &http.Client{Timeout: 10 * time.Second, Transport: netroute.Transport()}
	}
	return &LoginFlowManager{
		flows:   make(map[string]*LoginFlow),
		client:  client,
		probe:   probe,
		baseURL: OfficialBaseURL,
	}
}

// SetBaseURL 仅供单元测试或自建镜像网关注入使用
func (m *LoginFlowManager) SetBaseURL(url string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.baseURL = strings.TrimRight(url, "/")
}

func (m *LoginFlowManager) getBaseURL() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.baseURL == "" {
		return OfficialBaseURL
	}
	return m.baseURL
}

func (m *LoginFlowManager) getHomeDir() string {
	if m.probe != nil {
		return m.probe.Home
	}
	return ""
}

// cleanExpiredLocked 清理过期未完成的会话
func (m *LoginFlowManager) cleanExpiredLocked() {
	now := time.Now()
	for k, v := range m.flows {
		if now.After(v.ExpiresAt) {
			delete(m.flows, k)
		}
	}
}

type authStateResponse struct {
	Code      int    `json:"code"`
	Msg       string `json:"msg"`
	RequestId string `json:"requestId"`
	Data      struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	} `json:"data"`
}

type authTokenResponse struct {
	Code      int    `json:"code"`
	Msg       string `json:"msg"`
	RequestId string `json:"requestId"`
	Data      struct {
		AccessToken      string `json:"accessToken"`
		RefreshToken     string `json:"refreshToken"`
		ExpiresIn        int64  `json:"expiresIn"`
		RefreshExpiresIn int64  `json:"refreshExpiresIn"`
		Domain           string `json:"domain"`
	} `json:"data"`
}

type accountResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		UID      string `json:"uid"`
		Nickname string `json:"nickname"`
		Uin      string `json:"uin"`
		Avatar   string `json:"avatarUrl"`
	} `json:"data"`
}

// StartLoginFlow 发起官方拟真登录会话（国际版，默认登录成功后设为活跃）。
func (m *LoginFlowManager) StartLoginFlow(ctx context.Context) (*LoginFlow, error) {
	return m.startLoginFlow(ctx, variant.Intl, true)
}

// StartLoginFlowFor 发起指定档位的官方拟真登录会话。
// activate=false 时登录成功只纳管到多账号池，不抢占当前活跃账号。
func (m *LoginFlowManager) StartLoginFlowFor(ctx context.Context, side variant.ID, activate bool) (*LoginFlow, error) {
	return m.startLoginFlow(ctx, side, activate)
}

// SetBaseURLForSide 仅供测试：覆盖指定档位的登录网关地址。
func (m *LoginFlowManager) SetBaseURLForSide(side variant.ID, url string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if side == variant.CN {
		m.cnBaseURL = strings.TrimRight(url, "/")
		return
	}
	m.baseURL = strings.TrimRight(url, "/")
}

func (m *LoginFlowManager) baseFor(side variant.ID) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if side == variant.CN {
		if m.cnBaseURL != "" {
			return m.cnBaseURL
		}
		return OfficialCNBaseURL
	}
	if m.baseURL == "" {
		return OfficialBaseURL
	}
	return m.baseURL
}

func (m *LoginFlowManager) applyLoginHeaders(req *http.Request, side variant.ID) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	origin := OfficialCNOrigin
	domain := OfficialCNDomain
	if side != variant.CN {
		origin = OfficialBaseURL
		domain = OfficialAuthDomain
	}
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("X-Domain", domain)
	req.Header.Set("User-Agent", telemetry.UserAgent(""))
	if side == variant.CN {
		// 对齐 WorkBuddy Helper 实测可用的国内 CLI 授权头。
		req.Header.Set("X-Product", "SaaS")
		req.Header.Set("X-IDE-Type", "WorkBuddy")
		req.Header.Set("X-IDE-Name", "WorkBuddy")
		req.Header.Set("X-IDE-Version", "5.8.3")
		req.Header.Set("x-codebuddy-request", "1")
	}
	if devID := telemetry.DeviceID(m.getHomeDir()); devID != "" {
		req.Header.Set("X-Device-Id", devID)
	}
}

func (m *LoginFlowManager) startLoginFlow(ctx context.Context, side variant.ID, activate bool) (*LoginFlow, error) {
	if side != variant.CN && side != variant.Intl {
		side = variant.Intl
	}
	platform := "workbuddy-ai"
	if side == variant.CN {
		platform = "CLI"
	}
	stateURL := m.baseFor(side) + "/v2/plugin/auth/state?platform=" + platform
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, stateURL, bytes.NewBufferString("{}"))
	if err != nil {
		return nil, fmt.Errorf("创建授权请求失败: %w", err)
	}
	m.applyLoginHeaders(req, side)

	resp, err := m.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("向官方网关请求授权地址失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取授权响应失败: %w", err)
	}

	var res authStateResponse
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("解析授权响应 JSON 失败: %w", err)
	}

	if res.Code != 0 || res.Data.State == "" || res.Data.AuthURL == "" {
		return nil, fmt.Errorf("官方网关拒绝创建登录态: code=%d msg=%s", res.Code, res.Msg)
	}

	now := time.Now()
	flow := &LoginFlow{
		State:     res.Data.State,
		AuthURL:   res.Data.AuthURL,
		CreatedAt: now,
		ExpiresAt: now.Add(DefaultFlowTimeout),
		Side:      side,
		Activate:  activate,
	}

	m.mu.Lock()
	m.cleanExpiredLocked()
	m.flows[flow.State] = flow
	m.mu.Unlock()

	return flow, nil
}

// PollLoginStatus 轮询指定 state 的官方登录进度（使用发起时记录的档位）。
func (m *LoginFlowManager) PollLoginStatus(ctx context.Context, state string) (*FlowPollResult, error) {
	state = strings.TrimSpace(state)
	if state == "" {
		return &FlowPollResult{Status: "failed", Message: "state 不能为空"}, errors.New("state 不能为空")
	}

	m.mu.RLock()
	flow, exists := m.flows[state]
	m.mu.RUnlock()

	if !exists {
		return &FlowPollResult{
			Status:  "expired",
			Message: "登录会话不存在或已过期，请重新点击登录",
		}, nil
	}

	if time.Now().After(flow.ExpiresAt) {
		m.mu.Lock()
		delete(m.flows, state)
		m.mu.Unlock()
		return &FlowPollResult{
			Status:  "expired",
			Message: "登录等待已超时（5分钟），请重新发起",
		}, nil
	}

	side := flow.Side
	if side != variant.CN {
		side = variant.Intl
	}
	base := m.baseFor(side)
	// 请求官方获取 Token 接口
	tokenURL := fmt.Sprintf("%s/v2/plugin/auth/token?state=%s", base, state)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建轮询请求失败: %w", err)
	}
	m.applyLoginHeaders(req, side)

	resp, err := m.client.Do(req)
	if err != nil {
		return &FlowPollResult{Status: "pending", Message: "网络请求暂未连通，继续等待..."}, nil
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return &FlowPollResult{Status: "pending", Message: "读取响应中..."}, nil
	}

	var tokenRes authTokenResponse
	if err := json.Unmarshal(body, &tokenRes); err != nil {
		return &FlowPollResult{Status: "pending", Message: "解析响应中..."}, nil
	}

	// 用户还在网页登录中（国际/国内均可能返回 11217，国内另有 1001）
	if tokenRes.Code == CodeLoginPending || tokenRes.Code == 1001 {
		return &FlowPollResult{
			Status:  "pending",
			Message: "等待用户在浏览器中完成登录...",
		}, nil
	}

	// 官方返回其他非零错误码（如超时或已被撤销）
	if tokenRes.Code != 0 {
		return &FlowPollResult{
			Status:  "failed",
			Message: fmt.Sprintf("官方授权失败: [%d] %s", tokenRes.Code, tokenRes.Msg),
		}, nil
	}

	// 登录成功！提取 Token
	accessToken := strings.TrimSpace(tokenRes.Data.AccessToken)
	if accessToken == "" {
		return &FlowPollResult{
			Status:  "failed",
			Message: "授权返回成功但未能获取有效 Token",
		}, nil
	}

	// 进一步拉取该 Token 对应的用户详情
	uid, nickname := m.fetchAccountInfoFor(ctx, side, base, state, accessToken)
	if uid == "" {
		uid = extractUIDFromJWT(accessToken)
	}
	if strings.TrimSpace(uid) == "" {
		m.mu.Lock()
		delete(m.flows, state)
		m.mu.Unlock()
		return &FlowPollResult{
			Status:  "failed",
			Message: "未能识别该账号的唯一标识（UID 为空），为防止覆盖同档位已有账号，本次凭据未保存",
		}, nil
	}
	if nickname == "" {
		if side == variant.CN {
			nickname = "国内版用户"
		} else {
			nickname = "国际版用户"
		}
	}

	// 组装并保存进多账号池
	domain := tokenRes.Data.Domain
	if domain == "" {
		if side == variant.CN {
			domain = "www.codebuddy.cn"
		} else {
			domain = OfficialAuthDomain
		}
	}

	nowMs := time.Now().UnixMilli()
	var expiresAt, refreshExpiresAt int64
	if tokenRes.Data.ExpiresIn > 0 {
		expiresAt = nowMs + tokenRes.Data.ExpiresIn*1000
	}
	if tokenRes.Data.RefreshExpiresIn > 0 {
		refreshExpiresAt = nowMs + tokenRes.Data.RefreshExpiresIn*1000
	}

	acc := Account{
		UID:              uid,
		Nickname:         nickname,
		Token:            accessToken,
		RefreshToken:     strings.TrimSpace(tokenRes.Data.RefreshToken),
		ExpiresAt:        expiresAt,
		RefreshExpiresAt: refreshExpiresAt,
		Domain:           domain,
	}

	saved, err := SaveAccount(m.probe, side, acc, flow.Activate)
	if err != nil {
		return &FlowPollResult{
			Status:  "failed",
			Message: fmt.Sprintf("保存账号凭据失败: %v", err),
		}, nil
	}

	// 流程圆满完成，从活跃 flow 列表中移除
	m.mu.Lock()
	delete(m.flows, state)
	m.mu.Unlock()

	redacted := saved.Redact()
	msg := "官方拟真授权成功，账号已纳管到账号池！"
	if saved.Active {
		msg = "官方拟真授权成功，已纳管并激活账号！"
	}
	return &FlowPollResult{
		Status:   "success",
		Message:  msg,
		Account:  &redacted,
		Nickname: nickname,
		UID:      uid,
	}, nil
}

// fetchAccountInfoFor 拉取登录账号资料：国内版走 /v2/plugin/login/account，
// 国际版保持原有 /v2/plugin/account。
func (m *LoginFlowManager) fetchAccountInfoFor(ctx context.Context, side variant.ID, base, state, token string) (string, string) {
	if side == variant.CN {
		accountURL := base + "/v2/plugin/login/account?state=" + url.QueryEscape(state)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, accountURL, nil)
		if err != nil {
			return "", ""
		}
		m.applyLoginHeaders(req, side)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := m.client.Do(req)
		if err != nil {
			return "", ""
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return "", ""
		}
		var accRes struct {
			Code int `json:"code"`
			Data struct {
				UID          string `json:"uid"`
				EnterpriseID string `json:"enterpriseId"`
				Nickname     string `json:"nickname"`
				Uin          string `json:"uin"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &accRes); err != nil {
			return "", ""
		}
		if accRes.Code == 0 && accRes.Data.UID != "" {
			name := accRes.Data.Nickname
			if name == "" {
				name = accRes.Data.Uin
			}
			return accRes.Data.UID, name
		}
		return "", ""
	}
	return m.fetchAccountInfo(ctx, token)
}

// fetchAccountInfo 尝试使用获取到的 accessToken 换取真实用户资料
func (m *LoginFlowManager) fetchAccountInfo(ctx context.Context, token string) (string, string) {
	accountURL := m.getBaseURL() + "/v2/plugin/account"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, accountURL, nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Domain", OfficialAuthDomain)
	req.Header.Set("User-Agent", telemetry.UserAgent(""))
	if devID := telemetry.DeviceID(m.getHomeDir()); devID != "" {
		req.Header.Set("X-Device-Id", devID)
	}

	resp, err := m.client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", ""
	}

	var accRes accountResponse
	if err := json.Unmarshal(body, &accRes); err != nil {
		return "", ""
	}

	if accRes.Code == 0 && accRes.Data.UID != "" {
		name := accRes.Data.Nickname
		if name == "" {
			name = accRes.Data.Uin
		}
		return accRes.Data.UID, name
	}
	return "", ""
}

// extractUIDFromJWT 尝试从 JWT payload 中提取 uid 或 sub
func extractUIDFromJWT(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	seg := parts[1]
	if l := len(seg) % 4; l > 0 {
		seg += strings.Repeat("=", 4-l)
	}
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		raw, err = base64.StdEncoding.DecodeString(seg)
		if err != nil {
			return ""
		}
	}
	var payload struct {
		UID    string `json:"uid"`
		Sub    string `json:"sub"`
		UserId string `json:"userId"`
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ""
	}
	if payload.UID != "" {
		return payload.UID
	}
	if payload.Sub != "" {
		return payload.Sub
	}
	if payload.UserId != "" {
		return payload.UserId
	}
	return payload.UserID
}

// GetWebClientLoginURL 为指定档位（CN/Intl）生成带有官方单点登录（SSO）一次性 deviceCode 桥接的直达链接。
// 若无 RefreshToken 或换票失败，则安全降级回目标页面的普通绝对 URL。
func GetWebClientLoginURL(p *variant.Probe, side variant.ID, target string) string {
	if p == nil {
		p = variant.DefaultProbe()
	}
	if target == "" {
		if side == variant.CN {
			target = "/profile/plan"
		} else {
			target = "/profile/usage"
		}
	}
	if !strings.HasPrefix(target, "/") {
		target = "/" + target
	}

	fallbackHost := "https://www.workbuddy.ai"
	apiEndpoint := "https://www.workbuddy.ai"
	if side == variant.CN {
		fallbackHost = "https://www.workbuddy.cn"
		apiEndpoint = "https://www.workbuddy.cn"
	}

	fallbackURL := fallbackHost + target

	cred, err := Resolve(p, side)
	if err != nil || cred.Token == "" || cred.RefreshToken == "" {
		return fallbackURL
	}

	// 调用官方接口换取一次性 deviceCode（有效期 300 秒）
	req, err := http.NewRequest(http.MethodPost, apiEndpoint+"/v2/plugin/device/auth/code", bytes.NewReader([]byte("{}")))
	if err != nil {
		return fallbackURL
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cred.Token)
	req.Header.Set("X-User-Id", cred.UID)
	req.Header.Set("X-Refresh-Token", cred.RefreshToken)
	if cred.Domain != "" {
		req.Header.Set("X-Domain", cred.Domain)
	}

	// 注入真实 UA 和通用头
	for k, v := range telemetry.CommonHeaders(side, "", "") {
		req.Header.Set(k, v)
	}

	client := &http.Client{Timeout: 5 * time.Second, Transport: netroute.Transport()}
	resp, err := client.Do(req)
	if err != nil {
		return fallbackURL
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fallbackURL
	}

	var result struct {
		Code int `json:"code"`
		Data struct {
			DeviceCode string `json:"deviceCode"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || result.Code != 0 || result.Data.DeviceCode == "" {
		return fallbackURL
	}

	// 构建官方带 client-login 桥接的单点登录 URL：
	// 浏览器访问该 URL 会被下发 session Cookie 并 302 重定向到 target
	return fmt.Sprintf("%s/console/client-login?code=%s&target=%s",
		fallbackHost,
		url.QueryEscape(result.Data.DeviceCode),
		url.QueryEscape(target),
	)
}
