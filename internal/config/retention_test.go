package config

import (
	"strings"
	"testing"
	"time"
)

func TestRetention(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
		err   string
	}{
		{"none", 0, ""},
		{"62d", 62 * 24 * time.Hour, ""},
		{"1h", time.Hour, ""},
		{"59m", 0, "must be none or lie between 1h and 3650d, got 59m0s"},
		{"3651d", 0, "must be none or lie between"},
		{"0s", 0, "or none"},
		{"forever", 0, "or none"},
	} {
		cfg, err := Parse([]byte("node:\n  retention: " + tc.value + "\n"))
		switch {
		case tc.err != "":
			if err == nil || !strings.Contains(err.Error(), "node.retention") || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: error %v, want %q", tc.value, err, tc.err)
			}
		case err != nil:
			t.Errorf("%s: %v", tc.value, err)
		case cfg.Node.Retention.Std() != tc.want:
			t.Errorf("%s = %s (%s)", tc.value, cfg.Node.Retention.Std(), cfg.Node.Retention)
		}
	}
	if Retention(0).String() != "none" || Retention(62*day).String() != "62d" {
		t.Error("String does not write what the configuration file has")
	}
	if got := Default().Node.Retention; got != 0 {
		t.Errorf("default = %s, want none", got)
	}
	aDay := 24 * time.Hour
	if Retention(0).Limit(aDay) != aDay || Retention(time.Hour).Limit(aDay) != time.Hour || Retention(2*aDay).Limit(aDay) != aDay {
		t.Error("Limit is not the shorter of the two")
	}
}
