// 会话健康画像：把"这条会话有多重"从正文里量出来。
//
// # 为什么需要它
//
// 会话中心原来只有"超期 + 项目保底"一个候选维度。但让 WorkBuddy 启动
// 卡顿、让新任务一开就"加载中"的，往往不是最老的会话，而是**最大的**：
// 上下文峰值几十万 token、带着几十张截图、正文几十 MB 的那种。它们哪怕
// 只有几天没动，也会在客户端启动时被重新读一遍。
//
// 所以这里给每条 WB 会话算一份"体量画像"（Health）：
//
//	MaxContextTokens  正文里 context-usage 记录的最大值（真实上下文峰值）
//	Images/MediaBytes 正文里引用过的图片张数与字节数（blobs/ 下的媒体）
//	Lines             正文行数
//	BigContext        ≥ BigContextTokens
//	MediaHeavy        图片 ≥ MediaHeavyCount 张 或 媒体 ≥ MediaHeavyBytes
//	HugeFile          正文 ≥ HugeFileBytes
//
// 扫描全程只读：只读 jsonl，不动任何文件。阈值是经验值，集中放在这里，
// 界面与自动勾选规则都引用同一份常量，免得两边各写一个数慢慢漂掉。
package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const (
	// BigContextTokens 上下文峰值阈值：300k token。
	//
	// 用户 2026-12-30 的实测：一个 527k token 的会话会让 WorkBuddy 启动时
	// 直接恢复加载它，新任务退出也进不去首页。300k 是"已经明显偏重"的线。
	BigContextTokens = 300_000
	// MediaHeavyCount 图片张数阈值：8 张。截图会以 blob 形式留在正文引用里，
	// 张数一多，每次恢复都要重建整段多模态上下文。
	MediaHeavyCount = 8
	// MediaHeavyBytes 媒体字节阈值：5 MB。
	MediaHeavyBytes = 5 << 20
	// HugeFileBytes 正文文件大小阈值：10 MB。
	HugeFileBytes = 10 << 20
	// AutoPickProtectMs 自动勾选的保护窗口：最近 24 小时内**新建**的会话不默认勾选。
	//
	// 注意看的是 created_at 而不是 updated_at：WorkBuddy 启动恢复会话时会把
	// updated_at 刷成当前时间（2026-12-30 实测：69d52a92 这条 527k 上下文的
	// 老会话 updated_at 变成了 0 小时前），拿 updated_at 做窗口会把最该清的
	// 大上下文会话全挡掉。
	AutoPickProtectMs = 24 * 3600 * 1000
)

// Health 是一条 WB 会话正文的体量画像。
//
// 只有 WB 双档有值（它们的正文是 projects/<slug>/<id>.jsonl）；其它源
// 的正文形态不同，暂时为 nil，界面据此不显示徽章、也不自动勾选。
type Health struct {
	MaxContextTokens int   `json:"maxContextTokens,omitempty"`
	Lines            int   `json:"lines,omitempty"`
	Images           int   `json:"images,omitempty"`
	MediaBytes       int64 `json:"mediaBytes,omitempty"`
	// BigContext 上下文峰值 ≥ BigContextTokens。
	BigContext bool `json:"bigContext,omitempty"`
	// MediaHeavy 图片多 或 媒体字节大。
	MediaHeavy bool `json:"mediaHeavy,omitempty"`
	// HugeFile 正文文件 ≥ HugeFileBytes。
	HugeFile bool `json:"hugeFile,omitempty"`
}

// BodyIndex 导出 id → 正文 jsonl 路径的映射（WB 双档的 projects/ 目录）。
//
// 一次遍历建表，供需要按 id 找正文的批量调用方使用——逐条 FindBodyFiles
// 会变成 N 次整树遍历（36 条会话的预演就慢了 2 秒多，实测）。
func BodyIndex(dataDir string) map[string]string {
	return wbBodyIndex(dataDir)
}

// wbBodyIndex 一次遍历 projects/ 建出 id → jsonl 路径的映射。
//
// 不能对每条会话各 Walk 一次（107 条会话 × 整棵目录树 = 几百次遍历）。
// 文件名就是会话 id（`<id>.jsonl`），目录名是 cwd 推导的 slug、靠不住，
// 所以只认文件名不认目录——与 FindBodyFiles 同一判据。
//
// 跳过 `agent-` 前缀：那是子代理的影子转录，不是会话本身。
func wbBodyIndex(dataDir string) map[string]string {
	out := map[string]string{}
	if dataDir == "" {
		return out
	}
	root := filepath.Join(dataDir, "projects")
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		base := info.Name()
		if !strings.HasSuffix(base, ".jsonl") {
			return nil
		}
		id := strings.TrimSuffix(base, ".jsonl")
		if id == "" || strings.HasPrefix(id, "agent-") {
			return nil
		}
		if _, ok := out[id]; !ok {
			out[id] = path
		}
		return nil
	})
	return out
}

// scanWBHealth 流式读一份 WB 会话正文，算出体量画像。
//
// 只对含关键字的行做 JSON 解码：588 MB 的正文里绝大多数行是工具调用与
// 快照，真正要看的只有 `context-usage` 和带图片的 message 两类。整行
// 全解会让强制重扫从一秒级掉到十秒级。
//
// 读失败时返回已算出的部分（至少 HugeFile 按文件大小已定），不报错——
// 画像只是辅助信息，不该让整次扫描因为一个坏文件失败。
func scanWBHealth(path string, size int64) Health {
	h := Health{HugeFile: size >= HugeFileBytes}
	f, err := os.Open(path)
	if err != nil {
		return h
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	// 单行可能很大（工具输出、内嵌文本），默认 64KB 上限会直接让 Scan 失败。
	sc.Buffer(make([]byte, 64*1024), 64<<20)

	ctxNeedle := []byte(`"context-usage"`)
	imgNeedle := []byte(`"image_blob_ref"`)
	inImgNeedle := []byte(`"input_image"`)

	for sc.Scan() {
		line := sc.Bytes()
		h.Lines++

		if bytes.Contains(line, ctxNeedle) {
			var rec struct {
				Type          string `json:"type"`
				ContextTokens int    `json:"contextTokens"`
			}
			if json.Unmarshal(line, &rec) == nil &&
				rec.Type == "context-usage" && rec.ContextTokens > h.MaxContextTokens {
				h.MaxContextTokens = rec.ContextTokens
			}
		}

		if bytes.Contains(line, imgNeedle) || bytes.Contains(line, inImgNeedle) {
			var rec struct {
				Type    string `json:"type"`
				Content []struct {
					Type  string `json:"type"`
					Size  int64  `json:"size"`
					Image *struct {
						Size int64 `json:"size"`
					} `json:"image"`
				} `json:"content"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "message" {
				for _, c := range rec.Content {
					switch c.Type {
					case "image_blob_ref":
						// 旧格式：图片引用直接挂在 content 里。
						h.Images++
						h.MediaBytes += c.Size
					case "input_image":
						// 新格式：图片引用包在 image 字段里。
						h.Images++
						if c.Image != nil && c.Image.Size > 0 {
							h.MediaBytes += c.Image.Size
						} else {
							h.MediaBytes += c.Size
						}
					}
				}
			}
		}
	}

	h.BigContext = h.MaxContextTokens >= BigContextTokens
	h.MediaHeavy = h.Images >= MediaHeavyCount || h.MediaBytes >= MediaHeavyBytes
	return h
}

// autoPickSession 判断一条会话是否默认勾选（会话中心清理页的初始勾选）。
//
// 规则（全部要满足，或条件见末尾）：
//
//	① 有健康画像（目前只有 WB 双档）；
//	② 在项目内不是保底名次之内——保底最新 K 条永远不自动勾选；
//	③ 不是正在运行的会话（status=working），也不是 24 小时内新建的；
//	④ 满足任一"重"条件：原本的清理候选（超期）/ 大上下文 / 媒体多 / 超大文件。
//
// 自动勾选只是**默认值**，用户可以在界面上取消任意一条；它不是自动执行。
func autoPickSession(s *Session, keepPerProject int, nowMs int64) bool {
	if s == nil || s.Health == nil {
		return false
	}
	if s.Rank <= keepPerProject {
		return false
	}
	if s.Kind == "working" || s.Kind == "running" {
		return false
	}
	if s.CreatedMs > 0 && nowMs-s.CreatedMs < AutoPickProtectMs {
		return false
	}
	if s.Candidate {
		return true
	}
	h := s.Health
	return h.BigContext || h.MediaHeavy || h.HugeFile
}
