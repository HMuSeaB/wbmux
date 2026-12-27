package variant

import (
	"path/filepath"
	"strings"
	"testing"
)

// Issue #29：PATH 里的 /usr/bin/workbuddy 是软链，真实安装在
// /opt/WorkBuddy。不解析软链的话 list 会报
// /usr/bin/resources/... 这种不存在的配置路径。
func TestDetectResolvesPathSymlink(t *testing.T) {
	fs := newFakeFS()
	realExe := "/srv/WorkBuddy/workbuddy"
	fs.addFile("/usr/bin/workbuddy", nil)
	fs.addFile(realExe, nil)
	fs.addDir("/srv/WorkBuddy/resources")
	fs.addFile("/srv/WorkBuddy/resources/app.asar", nil)
	fs.addFile(filepath.Join("/srv/WorkBuddy/resources", filepath.FromSlash(ProductJSONRel)), []byte(`{}`))

	p := fs.probe("linux", "/home/tester", map[string]string{"PATH": "/usr/bin"})
	p.EvalSymlinks = func(path string) (string, error) {
		if path == "/usr/bin/workbuddy" {
			return realExe, nil
		}
		return path, nil
	}
	inst := p.Detect(CN, "")
	if !inst.Found {
		t.Fatalf("未找到安装: %v", inst.Problems)
	}
	if inst.Executable != realExe {
		t.Errorf("Executable = %q, 期望解析软链后的 %q", inst.Executable, realExe)
	}
	if inst.InstallDir != "/srv/WorkBuddy" {
		t.Errorf("InstallDir = %q, 期望 /srv/WorkBuddy", inst.InstallDir)
	}
	if !strings.HasPrefix(inst.ProductJSON, "/srv/WorkBuddy/") {
		t.Errorf("ProductJSON 应在真实安装目录下, 实际 %q", inst.ProductJSON)
	}
}

// 官方 Linux 包目录名大写：/opt/WorkBuddy、/opt/WorkBuddyAI。
func TestCommonDirsLinuxIncludesCapitalOpt(t *testing.T) {
	fs := newFakeFS()
	p := fs.probe("linux", "/home/tester", nil)
	cn, _ := Get(CN)
	intl, _ := Get(Intl)
	if got := strings.Join(p.commonDirs(cn), " "); !strings.Contains(got, "/opt/WorkBuddy") {
		t.Errorf("国内版常见目录应含 /opt/WorkBuddy, 实际 %s", got)
	}
	if got := strings.Join(p.commonDirs(intl), " "); !strings.Contains(got, "/opt/WorkBuddyAI") {
		t.Errorf("国际版常见目录应含 /opt/WorkBuddyAI, 实际 %s", got)
	}
}
