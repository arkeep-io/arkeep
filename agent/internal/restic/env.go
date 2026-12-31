package restic

import (
	"strings"

	"github.com/arkeep-io/arkeep/shared/s3provider"
)

// sftpRcloneEnvPrefix is the env prefix of the synthetic rclone remote the
// server builds for SFTP destinations (server/internal/destutil, remote name
// "arkeepsftp").
const sftpRcloneEnvPrefix = "RCLONE_CONFIG_ARKEEPSFTP_"

// sftpKnownHostsEnv carries the known_hosts content of an SFTP destination
// with a pinned host key (destutil.SFTPKnownHostsEnv on the server). It is not
// an rclone variable: buildCmd writes the content to a private file and sets
// rclone's KNOWN_HOSTS_FILE to it. KNOWN_HOSTS_FILE itself is not allowed, so
// the server can never point rclone at a file of its choosing.
const sftpKnownHostsEnv = "ARKEEP_SFTP_KNOWN_HOSTS"

// allowedDestEnv lists every backend env var the server may legitimately send
// in Destination.Env. Anything else is dropped before restic runs: restic and
// rclone honour variables such as RESTIC_PASSWORD_COMMAND, RESTIC_REPOSITORY
// or LD_PRELOAD that would let whoever configured a destination run commands
// on this host or redirect the repository. A new destination type that needs
// env vars must add them both here and in destutil.BuildEnv on the server.
var allowedDestEnv = map[string]bool{
	// S3
	"AWS_ACCESS_KEY_ID":     true,
	"AWS_SECRET_ACCESS_KEY": true,
	"AWS_DEFAULT_REGION":    true,
	// REST server
	"RESTIC_REST_USERNAME": true,
	"RESTIC_REST_PASSWORD": true,
	// SFTP (through the synthetic rclone remote)
	sftpRcloneEnvPrefix + "TYPE":    true,
	sftpRcloneEnvPrefix + "HOST":    true,
	sftpRcloneEnvPrefix + "USER":    true,
	sftpRcloneEnvPrefix + "PORT":    true,
	sftpRcloneEnvPrefix + "KEY_PEM": true,
	sftpRcloneEnvPrefix + "PASS":    true,
	sftpKnownHostsEnv:               true,
	// The host key algorithms of the pinned host keys, so the server presents
	// one of them (destutil.HostKeyAlgorithms).
	sftpRcloneEnvPrefix + "HOST_KEY_ALGORITHMS": true,
	// S3 options: consumed by buildCmd (s3Options, RESTIC_CACERT), never
	// passed to restic as variables.
	s3provider.EnvBucketLookup:  true,
	s3provider.EnvStorageClass:  true,
	s3provider.EnvListObjectsV1: true,
	s3provider.EnvCACert:        true,
}

// s3OptionEnv lists the S3 option variables that s3Options turns into
// "-o s3.*" flags.
var s3OptionEnv = map[string]bool{
	s3provider.EnvBucketLookup:  true,
	s3provider.EnvStorageClass:  true,
	s3provider.EnvListObjectsV1: true,
}

// destEnvValue returns the value of the destination variable name, compared
// case-insensitively like filterDestEnv.
func destEnvValue(env map[string]string, name string) (string, bool) {
	for k, v := range env {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

// filterDestEnv splits env into the allowed variables and the names of the
// rejected ones. Keys are compared case-insensitively because Windows env
// names are case-insensitive.
func filterDestEnv(env map[string]string) (allowed map[string]string, rejected []string) {
	allowed = make(map[string]string, len(env))
	for k, v := range env {
		if allowedDestEnv[strings.ToUpper(k)] {
			allowed[k] = v
		} else {
			rejected = append(rejected, k)
		}
	}
	return allowed, rejected
}
