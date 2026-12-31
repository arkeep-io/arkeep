// Package restoretest holds the settings and outcomes of an automatic restore
// test (ADR 0033), shared by the server, which schedules the tests, and the
// agent, which runs them.
package restoretest

import "fmt"

// Modes of a policy's restore tests.
const (
	// ModeOff runs no restore tests.
	ModeOff = "off"
	// ModeRestore restores a sample and checks that every file of it is there
	// with its size.
	ModeRestore = "restore"
	// ModeRestoreVerify also has restic read the restored files back and
	// compare their content with the snapshot (restic restore --verify).
	ModeRestoreVerify = "restore_verify"
)

// Outcomes of the test of one destination, from best to worst: a test with
// several snapshots reports the worst of them.
const (
	StatusPassed = "passed"
	// StatusSkippedSize: some of the data was not tested, because no file of
	// it fits the size limit.
	StatusSkippedSize = "skipped_size"
	// StatusSkippedDisk: the agent has too little free space for the sample.
	StatusSkippedDisk = "skipped_disk"
	StatusFailed      = "failed"
)

// DefaultMaxBytes is the default size limit of the sample restored from each
// snapshot: 1 GiB.
const DefaultMaxBytes int64 = 1 << 30

// Worse returns the worse of two outcomes. An unknown one counts as failed.
func Worse(a, b string) string {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func rank(status string) int {
	switch status {
	case StatusPassed:
		return 0
	case StatusSkippedSize:
		return 1
	case StatusSkippedDisk:
		return 2
	default:
		return 3
	}
}

// ValidateRun checks the settings of one test. ModeOff is refused: a policy
// without restore tests has nothing to run.
func ValidateRun(mode string, maxBytes int64) error {
	if mode != ModeRestore && mode != ModeRestoreVerify {
		return fmt.Errorf("unknown restore test mode %q", mode)
	}
	if maxBytes <= 0 {
		return fmt.Errorf("the size limit of a restore test must be positive, got %d", maxBytes)
	}
	return nil
}
