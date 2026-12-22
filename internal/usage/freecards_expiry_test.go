package usage

import (
	"encoding/json"
	"testing"
	"time"
)

func TestFreeCardExpiry(t *testing.T) {
	deductMs := time.Date(2026, 12, 24, 7, 2, 12, 0, time.Local).UnixMilli()

	// 确认官方返回的数字/字符串字段能按预期解出来（DeductionEndTime 是毫秒数字）。
	var decoded freeCardRaw
	raw := `{"ResourceId":"r1","PackageCode":"TCACA_code_007_x","CycleCapacitySize":"30","CycleCapacityRemain":25,"CycleCapacityUsed":5,"CycleEndTime":"2026-12-24 07:02:12","DeductionEndTime":1798066932000,"ExpiredTime":"2026-11-25 18:38:22"}`
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("解码 freeCardRaw 失败: %v", err)
	}
	if decoded.ResourceID != "r1" || decoded.PackageCode != "TCACA_code_007_x" || decoded.DeductionEndTime.String() != "1798066932000" {
		t.Errorf("freeCardRaw 字段解码异常: %+v", decoded)
	}
	if n, _ := decoded.CycleCapacityRemain.Float64(); n != 25 {
		t.Errorf("CycleCapacityRemain = %v, want 25", n)
	}
	cases := []struct {
		name    string
		raw     freeCardRaw
		wantRaw string
		wantMs  int64
		nonzero bool
	}{
		{
			name: "cycle 与 deduction 同一时刻保留 cycle 原文",
			raw: freeCardRaw{
				CycleEndTime:     "2026-12-24 07:02:12",
				DeductionEndTime: json.Number("1798066932000"),
			},
			wantRaw: "2026-12-24 07:02:12",
			wantMs:  deductMs,
			nonzero: true,
		},
		{
			name: "deduction 更早时取 deduction（转本地时间串）",
			raw: freeCardRaw{
				CycleEndTime:     "2026-12-31 23:59:59",
				DeductionEndTime: json.Number("1798066932000"),
			},
			wantRaw: "2026-12-24 07:02:12",
			wantMs:  deductMs,
			nonzero: true,
		},
		{
			name:    "只有 cycle",
			raw:     freeCardRaw{CycleEndTime: "2026-12-31 23:59:59"},
			wantRaw: "2026-12-31 23:59:59",
			wantMs:  time.Date(2026, 12, 31, 23, 59, 59, 0, time.Local).UnixMilli(),
			nonzero: true,
		},
		{
			name:    "没有 cycle 时回落 ExpiredTime",
			raw:     freeCardRaw{ExpiredTime: "2026-12-30 10:00:00"},
			wantRaw: "2026-12-30 10:00:00",
			wantMs:  time.Date(2026, 12, 30, 10, 0, 0, 0, time.Local).UnixMilli(),
			nonzero: true,
		},
		{
			name:    "两者都没有不编时间",
			raw:     freeCardRaw{},
			wantRaw: "",
			wantMs:  0,
		},
	}
	for _, c := range cases {
		gotRaw, gotMs := freeCardExpiry(c.raw)
		if gotRaw != c.wantRaw || gotMs != c.wantMs {
			t.Errorf("%s: got (%q,%d), want (%q,%d)", c.name, gotRaw, gotMs, c.wantRaw, c.wantMs)
		}
	}
}
