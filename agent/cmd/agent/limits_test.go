package main

import (
	"strings"
	"testing"

	"github.com/arkeep-io/arkeep/agent/internal/restic"
)

// TestRateLimitFlags verifies --limit-upload and --limit-download are read
// from the environment, converted to KiB/s, and that an unreadable value
// stops the agent rather than leaving the link unlimited.
func TestRateLimitFlags(t *testing.T) {
	t.Run("from the environment", func(t *testing.T) {
		t.Setenv("ARKEEP_LIMIT_UPLOAD", "512KiB")
		t.Setenv("ARKEEP_LIMIT_DOWNLOAD", "10 MiB/s")
		root := newRootCmd()
		up, _ := root.PersistentFlags().GetString("limit-upload")
		down, _ := root.PersistentFlags().GetString("limit-download")
		limits, err := (&config{limitUpload: up, limitDownload: down}).rateLimits()
		if err != nil {
			t.Fatalf("rateLimits: %v", err)
		}
		if want := (restic.Limits{UploadKiB: 512, DownloadKiB: 10240}); limits != want {
			t.Errorf("limits = %+v, want %+v", limits, want)
		}
	})

	t.Run("unset is no limit", func(t *testing.T) {
		limits, err := (&config{}).rateLimits()
		if err != nil || limits != (restic.Limits{}) {
			t.Errorf("rateLimits() = %+v, %v; want no limit", limits, err)
		}
	})

	t.Run("an invalid value is an error naming the setting", func(t *testing.T) {
		for _, cfg := range []config{{limitUpload: "fast"}, {limitDownload: "10 TiB"}} {
			_, err := cfg.rateLimits()
			if err == nil {
				t.Fatalf("rateLimits(%+v) succeeded, want an error", cfg)
			}
			if !strings.Contains(err.Error(), "ARKEEP_LIMIT_") {
				t.Errorf("error %q does not name the environment variable", err)
			}
		}
	})
}
