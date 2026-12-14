package webui

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// writeSyntheticAsar 造一个最小可用的 asar：头部 JSON + 4 字节对齐后的数据区。
//
// 为什么自己造：CI 上没有真的 WorkBuddy 安装包，而 asar 的头部格式是稳定契约，
// 用它做接口回归比 "等有真包再测" 可靠。真包回归在 internal/asarx 里另有一条。
func writeSyntheticAsar(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)

	var data bytes.Buffer
	fileNodes := map[string]any{}
	for _, n := range names {
		content := files[n]
		fileNodes[n] = map[string]any{
			"size":   len(content),
			"offset": strconv.Itoa(data.Len()),
		}
		data.WriteString(content)
	}
	headerJSON, err := json.Marshal(map[string]any{"files": fileNodes})
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(headerJSON)+8))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(headerJSON)+4))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(headerJSON)))
	buf.Write(headerJSON)
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
	buf.Write(data.Bytes())

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "app.asar")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUpdateDiffEndpoint(t *testing.T) {
	dir := t.TempDir()
	oldAsar := writeSyntheticAsar(t, filepath.Join(dir, "old"), map[string]string{
		"same.js":    "same",
		"gone.js":    "bye",
		"changed.js": "aa",
	})
	newAsar := writeSyntheticAsar(t, filepath.Join(dir, "new"), map[string]string{
		"same.js":    "same",
		"changed.js": "aa-changed",
		"new.js":     "hello",
	})

	s := newStorageTestServer(t, dir) // dataDirFn 指到临时目录，绝不碰真实客户端
	body := bytes.NewBufferString(`{"oldAsar":"` + strings.ReplaceAll(oldAsar, `\`, `\\`) +
		`","newAsar":"` + strings.ReplaceAll(newAsar, `\`, `\\`) + `"}`)
	rec := httptest.NewRecorder()
	s.handleUpdateDiff(rec, httptest.NewRequest(http.MethodPost, "/api/update/diff", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d，body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		OK     bool `json:"ok"`
		Counts struct {
			Added   int `json:"addedCount"`
			Removed int `json:"removedCount"`
			Changed int `json:"changedCount"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if !out.OK || out.Counts.Added != 1 || out.Counts.Removed != 1 || out.Counts.Changed != 1 {
		t.Fatalf("差异计数不对: %+v body=%s", out, rec.Body.String())
	}
}

func TestUpdateUnpackDryRunNeedsNo7z(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "WorkBuddy-fake.exe")
	if err := os.WriteFile(exe, []byte("not really an installer"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newStorageTestServer(t, dir)
	body := bytes.NewBufferString(`{"path":"` + strings.ReplaceAll(exe, `\`, `\\`) + `","dryRun":true}`)
	rec := httptest.NewRecorder()
	s.handleUpdateUnpack(rec, httptest.NewRequest(http.MethodPost, "/api/update/unpack", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 %d，body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if out["dryRun"] != true {
		t.Fatalf("预演没有被识别: %v", out)
	}
}

// 面板段落是 go:embed 的：改了 assets 忘了重建会静默少一块，只有断言能拦住。
func TestIndexPageCarriesUpdateInspect(t *testing.T) {
	page, err := RenderIndexPage()
	if err != nil {
		t.Fatalf("渲染单页失败: %v", err)
	}
	for _, want := range []string{"sec-update-inspect", "btn-update-unpack", "update-inspect-result"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("单页里缺少 %q", want)
		}
	}
}
