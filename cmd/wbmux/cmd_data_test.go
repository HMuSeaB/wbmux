package main

import "testing"

func TestParseIntervalMinutes(t *testing.T) {
	cases := map[string]int{"0": 0, "": 0, "60": 60, "30m": 30, "2h": 120}
	for in, want := range cases {
		got, err := parseIntervalMinutes(in)
		if err != nil || got != want {
			t.Errorf("parseIntervalMinutes(%q) = %d, %v；期望 %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"-5", "10s", "abc"} {
		if _, err := parseIntervalMinutes(bad); err == nil {
			t.Errorf("parseIntervalMinutes(%q) 应报错", bad)
		}
	}
}
