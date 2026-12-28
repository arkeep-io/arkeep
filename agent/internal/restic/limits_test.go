package restic

import (
	"context"
	"slices"
	"testing"

	"go.uber.org/zap"
)

func TestParseRate(t *testing.T) {
	tests := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{in: "", want: 0},
		{in: "0", want: 0},
		{in: "off", want: 0},
		{in: "OFF", want: 0},
		{in: "512", want: 512},
		{in: "512k", want: 512},
		{in: "512K", want: 512},
		{in: "512KiB", want: 512},
		{in: "512 KiB/s", want: 512},
		{in: "512kb/s", want: 512},
		{in: "10M", want: 10240},
		{in: "10MiB", want: 10240},
		{in: " 10 MiB/s ", want: 10240},
		{in: "1.5MiB", want: 1536},
		{in: "0.5", want: 1},
		{in: "2G", want: 2 * 1024 * 1024},
		{in: "10GiB/s", want: MaxLimitKiB},
		{in: "0 MiB", want: 0},
		{in: "11GiB", wantErr: true},
		{in: "0.4", wantErr: true},
		{in: "-5", wantErr: true},
		{in: "fast", wantErr: true},
		{in: "10 TiB", wantErr: true},
		{in: "10Mbit", wantErr: true},
		{in: "1.2.3M", wantErr: true},
		{in: "MiB", wantErr: true},
		{in: "1e3", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseRate(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseRate(%q) = %d, want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRate(%q): %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ParseRate(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

// TestBuildCmd_Limits verifies which transfer rate limits each restic command
// runs with: the destination's own, completed with the agent default per
// direction, the default left out for local destinations, and the flags
// placed before the subcommand, also for rclone destinations.
func TestBuildCmd_Limits(t *testing.T) {
	tests := []struct {
		name     string
		defaults Limits
		dest     Destination
		want     []string // args before the "snapshots" subcommand
	}{
		{
			name: "no limit anywhere",
			dest: Destination{Type: DestS3, RepoURL: "s3:s3.example.com/b"},
			want: []string{},
		},
		{
			name:     "agent default",
			defaults: Limits{UploadKiB: 512, DownloadKiB: 2048},
			dest:     Destination{Type: DestS3, RepoURL: "s3:s3.example.com/b"},
			want:     []string{"--limit-upload", "512", "--limit-download", "2048"},
		},
		{
			name:     "destination limits replace the default per direction",
			defaults: Limits{UploadKiB: 512, DownloadKiB: 2048},
			dest:     Destination{Type: DestS3, RepoURL: "s3:s3.example.com/b", Limits: Limits{UploadKiB: 100}},
			want:     []string{"--limit-upload", "100", "--limit-download", "2048"},
		},
		{
			name:     "the default does not apply to a local destination",
			defaults: Limits{UploadKiB: 512, DownloadKiB: 2048},
			dest:     Destination{Type: DestLocal, RepoURL: "/mnt/backup"},
			want:     []string{},
		},
		{
			name:     "a local destination keeps its own limits",
			defaults: Limits{UploadKiB: 512},
			dest:     Destination{Type: DestLocal, RepoURL: "/mnt/backup", Limits: Limits{DownloadKiB: 64}},
			want:     []string{"--limit-download", "64"},
		},
		{
			name:     "rclone destination",
			defaults: Limits{UploadKiB: 512},
			dest:     Destination{Type: DestRclone, RepoURL: "rclone:remote:backups"},
			want:     []string{"-o", rcloneProgramOption("/fake/rclone"), "--limit-upload", "512"},
		},
		{
			name:     "sftp destination, routed through rclone",
			defaults: Limits{DownloadKiB: 1024},
			dest:     Destination{Type: DestSFTP, RepoURL: "rclone:arkeepsftp:/srv/backups"},
			want:     []string{"-o", rcloneProgramOption("/fake/rclone"), "--limit-download", "1024"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := NewWrapperWithBinaries("/fake/restic", "/fake/rclone", zap.NewNop())
			w.SetDefaultLimits(tt.defaults)

			cmd := w.buildCmd(context.Background(), tt.dest, []string{"snapshots", "--json"})

			args := cmd.Args[1:] // without argv[0]
			sub := slices.Index(args, "snapshots")
			if sub == -1 {
				t.Fatalf("subcommand missing from %q", args)
			}
			if got := args[:sub]; !slices.Equal(got, tt.want) {
				t.Errorf("global args = %q, want %q", got, tt.want)
			}
			if got := args[sub:]; !slices.Equal(got, []string{"snapshots", "--json"}) {
				t.Errorf("subcommand args = %q, want them unchanged", got)
			}
		})
	}
}

// TestLimits_EveryCommand verifies the agent default reaches each kind of
// restic run the agent makes, not only backups: the limits are added in
// buildCmd, which every command goes through.
func TestLimits_EveryCommand(t *testing.T) {
	w := NewWrapperWithBinaries("/fake/restic", "/fake/rclone", zap.NewNop())
	w.SetDefaultLimits(Limits{UploadKiB: 256, DownloadKiB: 1024})
	dest := Destination{Type: DestRest, RepoURL: "rest:https://backup.example.com/repo"}

	forget, err := buildForgetArgs(RetentionPolicy{Last: 3}, []string{"policy:p1"})
	if err != nil {
		t.Fatal(err)
	}
	check, err := buildCheckArgs(CheckOptions{Mode: CheckModeFull})
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string][]string{
		"backup":  buildBackupArgs(BackupOptions{Sources: []string{"/data"}}, "linux"),
		"restore": buildRestoreArgs("abc123", "/restore", nil, nil, "linux"),
		"check":   check,
		"forget":  forget,
		"ls":      buildLsArgs("abc123", "/"),
		"dump":    buildDumpArgs("abc123", "/etc/hosts", false),
	}
	for name, args := range commands {
		t.Run(name, func(t *testing.T) {
			got := w.buildCmd(context.Background(), dest, args).Args[1:]
			want := append([]string{"--limit-upload", "256", "--limit-download", "1024"}, args...)
			if !slices.Equal(got, want) {
				t.Errorf("args = %q, want %q", got, want)
			}
		})
	}
}
