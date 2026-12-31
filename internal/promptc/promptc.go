// Package promptc 发现并确认本机运行的 promptc 本地数据面。
//
// promptc serve 启动时把自己的地址与令牌写进 ~/.promptc/run.json（与
// wbmux 自己的 ~/.wbmux/run.json 同构）。注入到 WorkBuddy 顶栏的「印谱」
// 入口靠这里发现它：文件不存在、地址不是回环地址、或 /api/health 探活
// 失败时返回空串——此时顶栏仍显示印谱胶囊，点击时提示先启动 promptc。
package promptc

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

const (
	runDirName    = ".promptc"
	runFileName   = "run.json"
	healthTimeout = 600 * time.Millisecond
)

// runFile 返回运行标记的完整路径；测试里可替换。
var runFile = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, runDirName, runFileName), nil
}

// info 是 ~/.promptc/run.json 里用得上的字段。
type info struct {
	URL    string `json:"url"`
	Origin string `json:"origin"`
	Token  string `json:"token"`
	PID    int    `json:"pid"`
}

// Lookup 返回本机可用 promptc 面板的带令牌地址；不可用时返回空串。
func Lookup() string {
	p, err := runFile()
	if err != nil || p == "" {
		return ""
	}
	return lookupAt(p)
}

// lookupAt 读运行标记并探活。空串表示没有可用的 promptc。
func lookupAt(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var in info
	if err := json.Unmarshal(raw, &in); err != nil {
		return ""
	}
	if in.URL == "" || in.Origin == "" || in.Token == "" {
		return ""
	}
	// 只认同机回环地址：run.json 被改坏或被塞进外网地址时不能把 iframe 指出去。
	if !isLoopback(in.URL) || !isLoopback(in.Origin) {
		return ""
	}
	if !alive(in) {
		return ""
	}
	return in.URL
}

// isLoopback 判断地址是不是本机 http 回环地址。
func isLoopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// alive 用 /api/health 确认那个端口上跑的确实是 promptc 且令牌有效。
//
// 与 wbmux 自己 instance.alive 同一思路：进程退出后端口可能被别的程序
// 复用，只做 TCP 连通性判断会把无关服务当成 promptc。
func alive(in info) bool {
	req, err := http.NewRequest(http.MethodGet, in.Origin+"/api/health", nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-Promptc-Token", in.Token)
	client := &http.Client{Timeout: healthTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		OK   bool   `json:"ok"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false
	}
	return body.OK && body.Name == "promptc"
}
