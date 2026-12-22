package destutil

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// Role is what a job does to a destination's repository, which decides the
// credentials it receives (ADR 0030).
type Role int

const (
	// RoleBackup covers every job that only adds to or reads the repository:
	// backups, restores, browsing, downloads, imports and snapshot syncs. It
	// always gets the destination's Credentials, never MaintenanceCredentials.
	RoleBackup Role = iota
	// RoleMaintenance covers the jobs that can remove data, which run on the
	// destination's maintenance agent only: retention sweeps (forget and
	// prune), integrity checks and repairs. It gets MaintenanceCredentials
	// when they are set, otherwise Credentials.
	RoleMaintenance
)

// MaintenanceCredentialTypes lists the destination types that accept
// maintenance credentials: those whose credentials Arkeep sends to the agent.
// local and rclone destinations have no credentials of their own (filesystem
// permissions, rclone.conf on each agent), and an SFTP server has no
// append-only mode for the user the backups would log in as.
var MaintenanceCredentialTypes = map[string]bool{"s3": true, "rest": true}

// ErrMaintenanceCredentialsType rejects maintenance credentials on a type
// that does not take them.
var ErrMaintenanceCredentialsType = errors.New("maintenance credentials are only supported for s3 and rest destinations")

// ErrMaintenanceCredentialsSame rejects maintenance credentials that log in as
// the same identity as the backup credentials: they would give backups the
// delete rights the split is meant to take away.
var ErrMaintenanceCredentialsSame = errors.New("the maintenance credentials must log in as another user or key than the backup credentials")

// HasMaintenanceCredentials reports whether dest has a maintenance credential
// set that ForRole would use.
func HasMaintenanceCredentials(dest *db.Destination) bool {
	return MaintenanceCredentialTypes[dest.Type] && strings.TrimSpace(string(dest.MaintenanceCredentials)) != ""
}

// ForRole returns a copy of dest that carries the credentials a job of role
// may receive, ready for BuildRepoURL, BuildEnv and CredentialHost. The copy
// never holds MaintenanceCredentials, so nothing built from it can leak them:
//
//   - RoleBackup: Credentials as stored.
//   - RoleMaintenance: MaintenanceCredentials in place of Credentials when
//     they are set. A rest destination's maintenance credentials may carry
//     their own "url" (a second rest-server without --append-only, for
//     example), which then replaces the configured URL.
//
// Without maintenance credentials both roles get the same destination, so the
// jobs behave exactly as they did before ADR 0030.
func ForRole(dest *db.Destination, role Role) *db.Destination {
	out := *dest
	out.MaintenanceCredentials = ""
	if role != RoleMaintenance || !HasMaintenanceCredentials(dest) {
		return &out
	}
	creds := string(dest.MaintenanceCredentials)
	out.Credentials = db.EncryptedString(creds)
	if dest.Type == "rest" {
		var c struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal([]byte(creds), &c); err == nil && strings.TrimSpace(c.URL) != "" {
			out.Config = withConfigValue(dest.Config, "url", strings.TrimSpace(c.URL))
		}
	}
	return &out
}

// withConfigValue returns config with key set to value. An unparsable config
// is replaced by one holding only that key.
func withConfigValue(config, key, value string) string {
	cfg := map[string]any{}
	if err := json.Unmarshal([]byte(config), &cfg); err != nil || cfg == nil {
		cfg = map[string]any{}
	}
	cfg[key] = value
	b, err := json.Marshal(cfg)
	if err != nil {
		return config
	}
	return string(b)
}

// ValidateMaintenanceCredentials checks the MaintenanceCredentials JSON of a
// destination of the given type, against its backup credentials when those
// are known (blank skips that comparison):
//
//   - s3: access_key and secret_key, as for the backup credentials;
//   - rest: user and password, optionally url, an http or https URL that
//     replaces the configured one for maintenance jobs. A user or a url is
//     required.
//
// The maintenance identity must differ from the backup one.
func ValidateMaintenanceCredentials(destType, creds, backupCreds string) error {
	if !MaintenanceCredentialTypes[destType] {
		return ErrMaintenanceCredentialsType
	}
	c, err := decodeStringMap(creds, "maintenance_credentials")
	if err != nil {
		return err
	}
	switch destType {
	case "s3":
		if err := requireFields(c, "maintenance_credentials", "access_key", "secret_key"); err != nil {
			return err
		}
	case "rest":
		u := strings.TrimSpace(c["url"])
		if strings.TrimSpace(c["user"]) == "" && u == "" {
			return errors.New("maintenance_credentials: a user or a url is required")
		}
		if u != "" {
			parsed, err := url.Parse(u)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return errors.New("maintenance_credentials.url must be an http or https URL")
			}
		}
	}
	if strings.TrimSpace(backupCreds) != "" && SameIdentity(destType, backupCreds, creds) {
		return ErrMaintenanceCredentialsSame
	}
	return nil
}

// SameIdentity reports whether two credential sets of a destination log in as
// the same identity: the same access key for s3, the same user at the same
// address for rest (an empty maintenance url means the configured one).
func SameIdentity(destType, backupCreds, maintenanceCreds string) bool {
	var b, m map[string]string
	if json.Unmarshal([]byte(backupCreds), &b) != nil || json.Unmarshal([]byte(maintenanceCreds), &m) != nil {
		return false
	}
	switch destType {
	case "s3":
		return strings.TrimSpace(b["access_key"]) == strings.TrimSpace(m["access_key"])
	case "rest":
		return strings.TrimSpace(m["url"]) == "" && strings.TrimSpace(b["user"]) == strings.TrimSpace(m["user"])
	}
	return false
}

// MaintenanceCredentialHost is CredentialHost for the maintenance credentials:
// the host they are sent to. It is "" when there are none.
func MaintenanceCredentialHost(dest *db.Destination) string {
	if !HasMaintenanceCredentials(dest) {
		return ""
	}
	return CredentialHost(ForRole(dest, RoleMaintenance))
}
