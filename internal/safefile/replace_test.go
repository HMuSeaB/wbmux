package safefile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceCreatesAndBacksUp(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "data.json")

	// 首次创建（expected == nil）
	if err := Replace(p, nil, []byte(`{"v":1}`), ".bak"); err != nil {
		t.Fatalf("create failed: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != `{"v":1}` {
		t.Fatalf("unexpected content: %q %v", got, err)
	}

	// 更新并生成备份
	if err := Replace(p, got, []byte(`{"v":2}`), ".bak"); err != nil {
		t.Fatalf("update failed: %v", err)
	}
	bak, err := os.ReadFile(p + ".bak")
	if err != nil || string(bak) != `{"v":1}` {
		t.Fatalf("backup mismatch: %q %v", bak, err)
	}
	got2, err := os.ReadFile(p)
	if err != nil || string(got2) != `{"v":2}` {
		t.Fatalf("updated mismatch: %q %v", got2, err)
	}

	// 期望旧内容不匹配时拒绝覆盖
	if err := Replace(p, []byte(`{"v":1}`), []byte(`{"v":3}`), ".bak"); err == nil {
		t.Fatal("expected conflict error when expected bytes do not match")
	}
	got3, _ := os.ReadFile(p)
	if string(got3) != `{"v":2}` {
		t.Fatalf("file should remain untouched on conflict, got %q", got3)
	}

	// 无残留临时文件
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "data.json" && e.Name() != "data.json.bak" {
			t.Errorf("unexpected leftover temp file: %s", e.Name())
		}
	}
}
