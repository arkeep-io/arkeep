package restoretest

import "testing"

func TestWorse(t *testing.T) {
	order := []string{StatusPassed, StatusSkippedSize, StatusSkippedDisk, StatusFailed}
	for i, a := range order {
		for j, b := range order {
			if got, want := Worse(a, b), order[max(i, j)]; got != want {
				t.Errorf("Worse(%q, %q) = %q, want %q", a, b, got, want)
			}
		}
	}
	if got := Worse("something else", StatusSkippedDisk); got != "something else" {
		t.Errorf("an unknown outcome must count as failed, got %q", got)
	}
}

func TestValidateRun(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		maxBytes int64
		ok       bool
	}{
		{ModeRestore, 1, true},
		{ModeRestoreVerify, DefaultMaxBytes, true},
		{ModeOff, DefaultMaxBytes, false},
		{"", DefaultMaxBytes, false},
		{ModeRestore, 0, false},
		{ModeRestore, -1, false},
	} {
		if err := ValidateRun(tc.mode, tc.maxBytes); (err == nil) != tc.ok {
			t.Errorf("ValidateRun(%q, %d) = %v, want ok %v", tc.mode, tc.maxBytes, err, tc.ok)
		}
	}
}
