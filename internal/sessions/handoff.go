// 会话交接：把上一个会话蒸馏成一份落盘的交接文档 + 一段短提示词。
//
// # 形态参考 zerogravity（zg）的「零损耗转生交接」
//
// 用户明确说过："没人想看那么长的会话记录"。所以交接不是把一长串消息
// 记录塞给新会话，而是拆成两层：
//
//	交接文档（落盘）  ~/.wbmux/handoffs/handoff_<id8>_<stamp>.md
//	                 结构化的精简蒸馏：最近 6 条诉求、改动文件、最近命令、
//	                 最近 2 条结论、当前状态、用户补充的下一步指令
//	短提示词（复制）  "这是上一个会话的交接。请先读取交接文档：<路径>…"
//	                 新会话只拿这几行，读文件后再继续
//
// 完整文档由 wbmux 小面板（/embed 的「最近交接」卡片）查看；会话中心的
// 交接弹窗只给"下一步指令"输入框和生成按钮，不再展示长记录。
//
// # 为什么是本地提取而不是调模型
//
// 交接稿要的是**准确**：用户提过哪些要求、最后停在哪、改过哪些文件。
// 这些都能从 jsonl 里原样取出来，不需要再烧一次模型、也不会因为模型
// 编造而把错误的前提带进新会话。
package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
)

// Handoff 是一个会话提炼出来的交接信息。
type Handoff struct {
	Title          string
	Project        string
	ID             string
	StartMs        int64
	EndMs          int64
	Lines          int
	MaxContext     int
	Images         int
	UserTurns      []string
	AssistantTurns []string
	Files          []string
	Commands       []string
	// Interrupted 为真：最后一条是用户消息且之后没有助手文本回复
	// （会话断在用户提问上，新会话第一件事应该是回应它）。
	Interrupted bool
	LastUser    string
}

// wbContent 是 message.content 里的一项（只取交接用得到的字段）。
type wbContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// wbHandoffLine 是解析 jsonl 行用的最小结构。
//
// 不解析 providerData / _meta：那些字段大且与交接无关。
type wbHandoffLine struct {
	Type          string      `json:"type"`
	Role          string      `json:"role"`
	Timestamp     int64       `json:"timestamp"`
	Name          string      `json:"name"`
	Arguments     string      `json:"arguments"`
	ContextTokens int         `json:"contextTokens"`
	AITitle       string      `json:"aiTitle"`
	Content       []wbContent `json:"content"`
}

var (
	reUserQuery = regexp.MustCompile(`(?s)<user_query>\s*(.*?)\s*</user_query>`)
	// 注入块（系统上下文 / 后台任务通知 / 历史摘要）不是用户说的话，整块去掉。
	// Go 的 regexp 不支持反向引用，所以逐个标签写死。
	reInjectedBlock = regexp.MustCompile(`(?s)<system-reminder[^>]*>.*?</system-reminder>` +
		`|<task-notification[^>]*>.*?</task-notification>` +
		`|<conversation_history_summary[^>]*>.*?</conversation_history_summary>` +
		`|<additional-data[^>]*>.*?</additional-data>`)
)

// extractUserText 从一条 user message 的 content 里取出用户真实说的话。
func extractUserText(content []wbContent) string {
	var parts []string
	for _, c := range content {
		if c.Type != "input_text" {
			continue
		}
		t := strings.TrimSpace(c.Text)
		if t == "" {
			continue
		}
		if m := reUserQuery.FindStringSubmatch(t); len(m) == 2 {
			if q := strings.TrimSpace(m[1]); q != "" {
				parts = append(parts, q)
			}
			continue
		}
		// 没有 <user_query> 标签：去掉注入块后还有内容才算用户输入。
		// 只认正文，纯标签残留（如 <task-notification> 的尾巴）丢弃。
		cleaned := strings.TrimSpace(reInjectedBlock.ReplaceAllString(t, ""))
		if cleaned == "" || strings.HasPrefix(cleaned, "<") {
			continue
		}
		// 系统注入的提示语（任务通知尾巴、续写提示）虽然长得像正文，但不是
		// 用户说的话，整条丢掉——否则交接稿的诉求列表里会混进一堆
		// "Use the TaskOutput tool with task_id=…"。
		if strings.Contains(t, "<task-notification") || strings.Contains(t, "[SYSTEM NOTIFICATION") ||
			strings.Contains(t, "<system-reminder") || strings.Contains(t, "<conversation_history_summary") ||
			strings.Contains(t, "Use the TaskOutput tool") ||
			strings.HasPrefix(cleaned, "Please continue with the conversation based on the summarized context") {
			continue
		}
		parts = append(parts, cleaned)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// parseHandoff 读一份 WB 会话正文，提炼交接信息。
func parseHandoff(bodyPath string) (*Handoff, error) {
	f, err := os.Open(bodyPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	h := &Handoff{}
	fileSeen := map[string]bool{}
	cmdSeen := map[string]bool{}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		h.Lines++
		// 快速跳过无关的行（工具结果、推理、快照）。json 可能是紧凑格式
		// 也可能带空格，所以两种写法都认。
		if !bytes.Contains(line, []byte(`"type"`)) ||
			!(bytes.Contains(line, []byte(`"message"`)) ||
				bytes.Contains(line, []byte(`"function_call"`)) ||
				bytes.Contains(line, []byte(`"context-usage"`)) ||
				bytes.Contains(line, []byte(`"ai-title"`))) {
			continue
		}
		var rec wbHandoffLine
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		if rec.Timestamp > 0 {
			if h.StartMs == 0 || rec.Timestamp < h.StartMs {
				h.StartMs = rec.Timestamp
			}
			if rec.Timestamp > h.EndMs {
				h.EndMs = rec.Timestamp
			}
		}
		switch rec.Type {
		case "ai-title":
			if rec.AITitle != "" {
				h.Title = rec.AITitle
			}
		case "context-usage":
			if rec.ContextTokens > h.MaxContext {
				h.MaxContext = rec.ContextTokens
			}
		case "message":
			for _, c := range rec.Content {
				if c.Type == "input_image" || c.Type == "image_blob_ref" {
					h.Images++
				}
			}
			switch rec.Role {
			case "user":
				if q := extractUserText(rec.Content); q != "" {
					h.UserTurns = append(h.UserTurns, q)
					h.LastUser = q
					h.Interrupted = true
				}
			case "assistant":
				var sb strings.Builder
				for _, c := range rec.Content {
					if c.Type == "output_text" && strings.TrimSpace(c.Text) != "" {
						sb.WriteString(c.Text)
					}
				}
				if s := strings.TrimSpace(sb.String()); s != "" {
					h.AssistantTurns = append(h.AssistantTurns, s)
					if len(h.AssistantTurns) > 6 {
						h.AssistantTurns = h.AssistantTurns[len(h.AssistantTurns)-6:]
					}
					h.Interrupted = false
				}
			}
		case "function_call":
			switch rec.Name {
			case "Write", "Edit":
				if p := filePathFromArgs(rec.Arguments); p != "" && !fileSeen[p] {
					fileSeen[p] = true
					h.Files = append(h.Files, p)
				}
			case "Bash", "PowerShell":
				if cmd := commandFromArgs(rec.Arguments); cmd != "" && !cmdSeen[cmd] {
					cmdSeen[cmd] = true
					h.Commands = append(h.Commands, cmd)
					if len(h.Commands) > 16 {
						h.Commands = h.Commands[len(h.Commands)-16:]
					}
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("读会话正文失败：%w", err)
	}
	return h, nil
}

// filePathFromArgs 从 Write/Edit 的 arguments JSON 字符串里取 file_path。
func filePathFromArgs(args string) string {
	if strings.TrimSpace(args) == "" {
		return ""
	}
	var a struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if json.Unmarshal([]byte(args), &a) != nil {
		return ""
	}
	if a.FilePath != "" {
		return a.FilePath
	}
	return a.Path
}

// commandFromArgs 从 Bash/PowerShell 的 arguments 里取命令（截短、单行）。
func commandFromArgs(args string) string {
	if strings.TrimSpace(args) == "" {
		return ""
	}
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal([]byte(args), &a) != nil {
		return ""
	}
	cmd := strings.TrimSpace(a.Command)
	if cmd == "" {
		return ""
	}
	cmd = strings.Join(strings.Fields(cmd), " ")
	return truncRunes(cmd, 160)
}

// truncRunes 按字符截断，避免把中文从中间切坏。
func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// middleTrunc 保留开头 head 与结尾 tail 个字符，中间用省略号。
func middleTrunc(s string, head, tail int) string {
	r := []rune(s)
	if len(r) <= head+tail {
		return s
	}
	return string(r[:head]) + "\n…（中间省略）…\n" + string(r[len(r)-tail:])
}

// HandoffDir 是交接文档的默认落盘目录（~/.wbmux/handoffs）。
//
// 不写进项目目录：项目目录可能被 git 跟踪，交接文档是个人工作产物，
// 集中在 wbmux 自己的数据目录下更好找也更好清。
func HandoffDir() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "handoffs"), nil
}

// Document 把交接信息渲染成落盘的完整交接文档（结构参考 zg 的转生交接）。
//
// 精简是刻意的：诉求只取最近 6 条（每条 220 字）、结论只取最近 2 条
// （每条 2600 字）、文件 30 个、命令 8 条。完整长记录留在原会话里，
// 需要时再回原会话翻。
func (h *Handoff) Document(meta Session, note string, now time.Time) string {
	title := h.Title
	if title == "" {
		title = meta.Title
	}
	if title == "" {
		title = "(无标题)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# 会话交接：%s（%s）\n\n", title, shortHandoffID(meta.ID))
	b.WriteString("- **来源会话**：`" + meta.ID + "`（" + string(meta.Vendor) + "）\n")
	if meta.ProjectRaw != "" {
		b.WriteString("- **工作区路径**：`" + meta.ProjectRaw + "`\n")
	}
	fmt.Fprintf(&b, "- **交接生成时间**：%s\n", now.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "- **原会话体量**：上下文峰值 %dk tokens · 图片 %d 张 · 正文 %s · %d 行\n",
		h.MaxContext/1000, h.Images, humanBytes(meta.SizeBytes), h.Lines)
	fmt.Fprintf(&b, "- **原会话时间范围**：%s ~ %s\n\n", handoffTime(h.StartMs), handoffTime(h.EndMs))

	b.WriteString("## 一、用户核心诉求轨迹\n")
	if len(h.UserTurns) == 0 {
		b.WriteString("（没有提取到用户消息）\n")
	} else {
		const keepTurns = 6
		start := 0
		if len(h.UserTurns) > keepTurns {
			start = len(h.UserTurns) - keepTurns
			fmt.Fprintf(&b, "（较早的 %d 条略，以下是最近 %d 条）\n", start, keepTurns)
		}
		for i, q := range h.UserTurns[start:] {
			fmt.Fprintf(&b, "%d. %s\n", i+1, truncRunes(q, 220))
		}
	}
	b.WriteString("\n")

	b.WriteString("## 二、涉及修改的关键文件\n")
	if len(h.Files) == 0 {
		b.WriteString("（未检测到直接编辑文件）\n")
	} else {
		const maxFiles = 30
		for i, f := range h.Files {
			if i == maxFiles {
				fmt.Fprintf(&b, "- …（另有 %d 个）\n", len(h.Files)-maxFiles)
				break
			}
			b.WriteString("- `" + f + "`\n")
		}
	}
	b.WriteString("\n")

	if len(h.Commands) > 0 {
		b.WriteString("## 三、最近执行的关键命令\n")
		const keepCmds = 8
		start := 0
		if len(h.Commands) > keepCmds {
			start = len(h.Commands) - keepCmds
		}
		for _, c := range h.Commands[start:] {
			b.WriteString("- `" + c + "`\n")
		}
		b.WriteString("\n")
	}

	b.WriteString("## 四、最近阶段交付与结论\n")
	if len(h.AssistantTurns) == 0 {
		b.WriteString("（原会话暂无文本结论）\n")
	} else {
		start := 0
		if len(h.AssistantTurns) > 2 {
			start = len(h.AssistantTurns) - 2
		}
		for i, rep := range h.AssistantTurns[start:] {
			fmt.Fprintf(&b, "### 结论 %d\n\n%s\n\n", i+1, middleTrunc(rep, 1800, 700))
		}
	}

	b.WriteString("## 五、当前状态\n")
	if h.Interrupted && h.LastUser != "" {
		b.WriteString("会话中断在用户的最新提问上（助手还没有处理）：\n")
		b.WriteString("> " + truncRunes(h.LastUser, 500) + "\n\n")
	} else {
		b.WriteString("上一个会话停在助手的结论处，可以从那里继续推进。\n\n")
	}

	trimmed := strings.TrimSpace(note)
	if trimmed != "" {
		b.WriteString("## 六、用户补充的下一步指令\n\n" + trimmed + "\n")
	} else {
		b.WriteString("## 六、用户补充的下一步指令\n\n（未填写）\n")
	}
	return b.String()
}

// HandoffStats 是交接文档的统计摘要（界面提示用）。
type HandoffStats struct {
	UserTurns int `json:"userTurns"`
	Files     int `json:"files"`
	Commands  int `json:"commands"`
	Replies   int `json:"replies"`
}

// HandoffSaved 是一次交接生成的结果。
type HandoffSaved struct {
	ID        string       `json:"id"`
	Title     string       `json:"title"`
	FileName  string       `json:"fileName"`
	FilePath  string       `json:"filePath"`
	Prompt    string       `json:"prompt"`
	CreatedAt int64        `json:"createdAt"`
	Stats     HandoffStats `json:"stats"`
}

// HandoffMeta 是交接列表里的一条（小面板用）。
type HandoffMeta struct {
	File      string `json:"file"`
	Title     string `json:"title"`
	ID        string `json:"id"`
	CreatedAt int64  `json:"createdAt"`
	Size      int64  `json:"size"`
}

// SaveHandoff 生成交接文档、落盘，并返回短提示词。
//
// 只读原会话 + 只写 handoffs 目录。dir 为空时用默认目录（测试传临时目录）。
// 落盘用临时文件 + rename，避免写一半留下残文件被列表读到。
func SaveHandoff(idx *Index, id string, dataDirOf func(Vendor) string, note, dir string) (*HandoffSaved, error) {
	if idx == nil {
		return nil, fmt.Errorf("会话索引为空")
	}
	var meta *Session
	for i := range idx.Sessions {
		if idx.Sessions[i].ID == id {
			meta = &idx.Sessions[i]
			break
		}
	}
	if meta == nil {
		return nil, fmt.Errorf("没找到这个会话（可能已经删了，或不在当前扫描范围）")
	}
	if meta.Vendor != VendorWBCN && meta.Vendor != VendorWBIntl {
		return nil, fmt.Errorf("%s 暂不支持生成交接（目前只支持 WorkBuddy 会话）", meta.Vendor.Label())
	}
	dd := ""
	if dataDirOf != nil {
		dd = dataDirOf(meta.Vendor)
	}
	bodies := FindBodyFiles(dd, id)
	if len(bodies) == 0 {
		return nil, fmt.Errorf("没找到这个会话的正文文件（可能已被清理）")
	}
	h, err := parseHandoff(bodies[0])
	if err != nil {
		return nil, err
	}
	h.Project = meta.ProjectRaw
	h.ID = meta.ID

	if strings.TrimSpace(dir) == "" {
		dir, err = HandoffDir()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建交接目录失败：%w", err)
	}
	now := time.Now()
	doc := h.Document(*meta, note, now)
	fileName := fmt.Sprintf("handoff_%s_%s.md", shortHandoffID(meta.ID), now.Format("20060102_150405"))
	filePath := filepath.Join(dir, fileName)
	// 同一秒生成两次时避免覆盖：加序号。
	for i := 2; ; i++ {
		if _, err := os.Stat(filePath); os.IsNotExist(err) {
			break
		}
		fileName = fmt.Sprintf("handoff_%s_%s_%d.md", shortHandoffID(meta.ID), now.Format("20060102_150405"), i)
		filePath = filepath.Join(dir, fileName)
	}
	tmp := filePath + ".tmp"
	if err := os.WriteFile(tmp, []byte(doc), 0o600); err != nil {
		return nil, fmt.Errorf("写交接文档失败：%w", err)
	}
	if err := os.Rename(tmp, filePath); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("写交接文档失败：%w", err)
	}
	// 同一个会话只保留最新一份交接：重新生成后清掉该会话的旧文件，
	// 否则小面板的「最近交接」会被同一对话的历史快照刷屏。
	pruneOlderHandoffs(dir, shortHandoffID(meta.ID), fileName)

	title := h.Title
	if title == "" {
		title = meta.Title
	}
	prompt := buildStarterPrompt(title, filePath, note)
	return &HandoffSaved{
		ID:        meta.ID,
		Title:     title,
		FileName:  fileName,
		FilePath:  filePath,
		Prompt:    prompt,
		CreatedAt: now.UnixMilli(),
		Stats: HandoffStats{
			UserTurns: len(h.UserTurns),
			Files:     len(h.Files),
			Commands:  len(h.Commands),
			Replies:   len(h.AssistantTurns),
		},
	}, nil
}

// buildStarterPrompt 生成复制给新会话的短提示词（几行，不含长记录）。
func buildStarterPrompt(title, filePath, note string) string {
	var b strings.Builder
	b.WriteString("这是上一个会话")
	if title != "" {
		b.WriteString("（「" + title + "」）")
	}
	b.WriteString("的交接。请先读取交接文档：\n")
	b.WriteString(filePath)
	b.WriteString("\n\n")
	if n := strings.TrimSpace(note); n != "" {
		b.WriteString("请重点继续处理以下需求：\n")
		b.WriteString(n)
	} else {
		b.WriteString("读完后请用 3-5 句简明确认你已掌握当前进度，然后等待我的下一步指令。")
	}
	return b.String()
}

// shortHandoffID 取会话 id 的前 8 位（文件名/标题里用）。
func shortHandoffID(id string) string {
	if len(id) >= 8 {
		return id[:8]
	}
	if id == "" {
		return "unknown"
	}
	return id
}

// humanBytes 与界面上的大小口径一致（MB/KB）。
func humanBytes(n int64) string {
	switch {
	case n <= 0:
		return "0 B"
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// ListHandoffs 列出最近的交接文档（按修改时间倒序，最多 20 条）。
//
// 目录不存在不算错误：还没生成过交接时返回空列表，小面板显示"还没有交接"。
func ListHandoffs(dir string) ([]HandoffMeta, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = HandoffDir()
		if err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []HandoffMeta{}, nil
		}
		return nil, err
	}
	var out []HandoffMeta
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "handoff_") || !strings.HasSuffix(name, ".md") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		meta := HandoffMeta{
			File:      name,
			Title:     strings.TrimSuffix(name, ".md"),
			ID:        parseHandoffIDFromName(name),
			CreatedAt: info.ModTime().UnixMilli(),
			Size:      info.Size(),
		}
		if f, err := os.Open(filepath.Join(dir, name)); err == nil {
			rd := bufio.NewReader(f)
			if line, err := rd.ReadString('\n'); err == nil || line != "" {
				t := strings.TrimSpace(line)
				t = strings.TrimPrefix(t, "# ")
				if strings.HasPrefix(t, "会话交接：") {
					t = strings.TrimPrefix(t, "会话交接：")
					// 去掉尾部的（id8）
					if i := strings.LastIndex(t, "（"); i > 0 && strings.HasSuffix(t, "）") {
						t = t[:i]
					}
					if t = strings.TrimSpace(t); t != "" {
						meta.Title = t
					}
				}
			}
			_ = f.Close()
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].File > out[j].File
	})
	// 历史目录里可能残留同一会话的多份交接（旧版本每次生成都新建文件）。
	// 列表按会话去重、只展示最新一份；磁盘清理交给 pruneOlderHandoffs。
	dedup := out[:0]
	seen := map[string]bool{}
	for _, it := range out {
		if it.ID != "" {
			if seen[it.ID] {
				continue
			}
			seen[it.ID] = true
		}
		dedup = append(dedup, it)
	}
	out = dedup
	if len(out) > 20 {
		out = out[:20]
	}
	return out, nil
}

// pruneOlderHandoffs 删除同一会话（同一 id8）下除 keepFile 之外的旧交接文件。
// 失败静默忽略：清理旧文件不影响新交接已经落盘。
func pruneOlderHandoffs(dir, id8, keepFile string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == keepFile || !strings.HasPrefix(name, "handoff_") || !strings.HasSuffix(name, ".md") {
			continue
		}
		if parseHandoffIDFromName(name) == id8 {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// parseHandoffIDFromName 从 handoff_<id8>_<stamp>.md 里取 id8。
func parseHandoffIDFromName(name string) string {
	base := strings.TrimPrefix(name, "handoff_")
	if i := strings.Index(base, "_"); i > 0 {
		return base[:i]
	}
	return ""
}

// ReadHandoff 读取一份交接文档（只允许 handoffs 目录下的 handoff_*.md）。
//
// 文件名先过校验：只接受 basename、.md 后缀、handoff_ 前缀——挡住
// `..\\..\\config.json` 这类路径穿越。
func ReadHandoff(dir, file string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = HandoffDir()
		if err != nil {
			return "", err
		}
	}
	if file == "" || file != filepath.Base(file) ||
		!strings.HasPrefix(file, "handoff_") || !strings.HasSuffix(file, ".md") ||
		strings.Contains(file, "..") || strings.ContainsAny(file, `/\`) {
		return "", fmt.Errorf("非法的交接文件名")
	}
	p := filepath.Join(dir, file)
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("读取交接文档失败：%w", err)
	}
	if len(raw) > 2<<20 {
		return "", fmt.Errorf("交接文档过大（>2MB）")
	}
	return string(raw), nil
}

// DeleteHandoff 删除一份交接文档（只允许 handoffs 目录下的 handoff_*.md）。
//
// 文件名先过与 ReadHandoff 同一套校验：只接受 basename、.md 后缀、
// handoff_ 前缀——挡住 `..\\..\\config.json` 这类路径穿越。
func DeleteHandoff(dir, file string) error {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = HandoffDir()
		if err != nil {
			return err
		}
	}
	if file == "" || file != filepath.Base(file) ||
		!strings.HasPrefix(file, "handoff_") || !strings.HasSuffix(file, ".md") ||
		strings.Contains(file, "..") || strings.ContainsAny(file, `/\`) {
		return fmt.Errorf("非法的交接文件名")
	}
	if err := os.Remove(filepath.Join(dir, file)); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("交接文档不存在（可能已被删除）")
		}
		return fmt.Errorf("删除交接文档失败：%w", err)
	}
	return nil
}

// CleanHandoffs 只保留最近 keep 份交接文档（按修改时间倒序），其余 handoff_*.md
// 删除；keep <= 0 表示全部清空。返回删除份数与释放字节数。
//
// 目录里可能残留同一会话的多份旧交接（旧版本每次生成都新建文件；列表按会话
// 去重只展示最新一份），这里按文件时间全局排序清理，会连这些隐藏的旧文件
// 一起带走。
func CleanHandoffs(dir string, keep int) (removed int, freedBytes int64, err error) {
	if strings.TrimSpace(dir) == "" {
		dir, err = HandoffDir()
		if err != nil {
			return 0, 0, err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	type hf struct {
		name string
		mod  time.Time
		size int64
	}
	var files []hf
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "handoff_") || !strings.HasSuffix(name, ".md") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, hf{name: name, mod: info.ModTime(), size: info.Size()})
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mod.Equal(files[j].mod) {
			return files[i].mod.After(files[j].mod)
		}
		return files[i].name > files[j].name
	})
	if keep < 0 {
		keep = 0
	}
	if keep >= len(files) {
		return 0, 0, nil
	}
	for _, x := range files[keep:] {
		if err := os.Remove(filepath.Join(dir, x.name)); err != nil {
			continue
		}
		removed++
		freedBytes += x.size
	}
	return removed, freedBytes, nil
}

// CurrentSessionWithin 是"当前对话"的活跃窗口：jsonl 最后写入在这么久以内才算。
const CurrentSessionWithin = 30 * time.Minute

// CurrentSession 是自动识别出来的"当前对话 / 最近对话"。
type CurrentSession struct {
	ID      string `json:"id"`
	Vendor  Vendor `json:"vendor"`
	MTimeMs int64  `json:"mtimeMs"`
	// AgeSec 距最后一次写入的秒数（≥0）。
	AgeSec int64 `json:"ageSec"`
	// Active 为 true 表示最后一次写入还在活跃窗口（CurrentSessionWithin）内。
	Active bool `json:"active"`
}

// DetectRecent 返回最近写入的 WorkBuddy 会话正文，不设时间窗口。
//
// 为什么不再只看 30 分钟：WorkBuddy 没有把"当前打开的会话 id"写到任何稳定
// 可读的地方（renderer 的 sessionStorage 那条是短暂写一下就删的，React 路由
// 只有 "/"，侧栏选中态也没有 DOM 标记），所以只能从 projects/<slug>/<id>.jsonl
// 的 mtime 推。用户切回几小时前的对话阅读时，30 分钟硬窗口会把"当前对话"
// 判成"未检测到"（2026-12-30 用户报），面板上的「交接当前对话」直接变灰。
//
// 现在永远返回最近写入的那条，再用 Active 标出它是否还在活跃窗口里；
// 面板按"X 前写入"如实显示，按钮始终可点。
func DetectRecent(dataDirOf func(Vendor) string) (*CurrentSession, error) {
	var best CurrentSession
	for _, v := range []Vendor{VendorWBCN, VendorWBIntl} {
		dir := ""
		if dataDirOf != nil {
			dir = dataDirOf(v)
		}
		for id, p := range wbBodyIndex(dir) {
			fi, err := os.Stat(p)
			if err != nil {
				continue
			}
			mt := fi.ModTime().UnixMilli()
			if mt > best.MTimeMs {
				best = CurrentSession{ID: id, Vendor: v, MTimeMs: mt}
			}
		}
	}
	if best.ID == "" {
		return nil, fmt.Errorf("没有找到任何 WorkBuddy 会话正文")
	}
	age := time.Since(time.UnixMilli(best.MTimeMs))
	if age < 0 {
		age = 0
	}
	best.AgeSec = int64(age / time.Second)
	best.Active = age <= CurrentSessionWithin
	return &best, nil
}

// DetectCurrent 从 WB 会话正文的修改时间里识别"当前正在进行的对话"。
//
// 只认最近 CurrentSessionWithin 内写入过的会话；超窗报错（"正在聊"的语义）。
// 面板的「当前对话」卡片改用 DetectRecent——它要显示的是"最近对话"，
// 哪怕最后一次写入在几小时前。
//
// within <= 0 时用默认窗口 CurrentSessionWithin。
func DetectCurrent(dataDirOf func(Vendor) string, within time.Duration) (*CurrentSession, error) {
	if within <= 0 {
		within = CurrentSessionWithin
	}
	best, err := DetectRecent(dataDirOf)
	if err != nil {
		return nil, err
	}
	age := time.Since(time.UnixMilli(best.MTimeMs))
	if age > within {
		return nil, fmt.Errorf("没有检测到正在进行的对话（最近一次会话写入在 %d 分钟前）", int(age.Minutes()))
	}
	best.Active = true
	return best, nil
}

func handoffTime(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	return time.UnixMilli(ms).Format("2006-01-02 15:04")
}
