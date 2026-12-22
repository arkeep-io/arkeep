package destutil

import (
	"errors"
	"reflect"
	"testing"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

const (
	backupS3Creds      = `{"access_key":"BACKUPKEY","secret_key":"backup-secret"}`
	maintenanceS3Creds = `{"access_key":"MAINTKEY","secret_key":"maintenance-secret"}`
)

func s3Dest(maintenance string) *db.Destination {
	return &db.Destination{
		Type:                   "s3",
		Config:                 `{"bucket":"b","endpoint":"s3.example.com","region":"eu-west-1"}`,
		Credentials:            db.EncryptedString(backupS3Creds),
		MaintenanceCredentials: db.EncryptedString(maintenance),
	}
}

// TestForRole_S3 checks which credentials each role's environment carries.
func TestForRole_S3(t *testing.T) {
	dest := s3Dest(maintenanceS3Creds)

	backup := ForRole(dest, RoleBackup)
	if got := BuildEnv(backup); got["AWS_ACCESS_KEY_ID"] != "BACKUPKEY" || got["AWS_SECRET_ACCESS_KEY"] != "backup-secret" {
		t.Errorf("backup env = %v, want the backup key", got)
	}
	if backup.MaintenanceCredentials != "" {
		t.Error("backup copy still holds the maintenance credentials")
	}

	maint := ForRole(dest, RoleMaintenance)
	env := BuildEnv(maint)
	if env["AWS_ACCESS_KEY_ID"] != "MAINTKEY" || env["AWS_SECRET_ACCESS_KEY"] != "maintenance-secret" {
		t.Errorf("maintenance env = %v, want the maintenance key", env)
	}
	if env["AWS_DEFAULT_REGION"] != "eu-west-1" {
		t.Errorf("maintenance env lost the region: %v", env)
	}
	if BuildRepoURL(maint) != BuildRepoURL(dest) {
		t.Errorf("maintenance repo URL = %q, want %q", BuildRepoURL(maint), BuildRepoURL(dest))
	}
	if maint.MaintenanceCredentials != "" {
		t.Error("maintenance copy still holds the maintenance credentials field")
	}

	// The caller's destination is left untouched.
	if string(dest.Credentials) != backupS3Creds || string(dest.MaintenanceCredentials) != maintenanceS3Creds {
		t.Error("ForRole modified the destination it was given")
	}
}

// TestForRole_NoMaintenanceCredentials checks that without maintenance
// credentials both roles get the destination as it is: the behaviour before
// ADR 0030.
func TestForRole_NoMaintenanceCredentials(t *testing.T) {
	for _, dest := range []*db.Destination{
		s3Dest(""),
		s3Dest("   "),
		{Type: "rest", Config: `{"url":"https://rest.example.com/repo"}`, Credentials: `{"user":"u","password":"p"}`},
		{Type: "local", Config: `{"path":"/backups"}`},
	} {
		for _, role := range []Role{RoleBackup, RoleMaintenance} {
			got := ForRole(dest, role)
			if !reflect.DeepEqual(BuildEnv(got), BuildEnv(dest)) || BuildRepoURL(got) != BuildRepoURL(dest) || got.Credentials != dest.Credentials {
				t.Errorf("%s role %d: env/url/credentials differ from the destination's own", dest.Type, role)
			}
		}
	}
}

// TestForRole_IgnoredForOtherTypes checks that maintenance credentials stored
// on a type that does not take them (only possible by editing the database)
// are never used.
func TestForRole_IgnoredForOtherTypes(t *testing.T) {
	dest := &db.Destination{
		Type:                   "sftp",
		Config:                 `{"host":"h","user":"u","path":"/p"}`,
		Credentials:            `{"password":"backup-pass"}`,
		MaintenanceCredentials: `{"password":"maint-pass"}`,
	}
	if HasMaintenanceCredentials(dest) {
		t.Error("HasMaintenanceCredentials = true for sftp")
	}
	if got := ForRole(dest, RoleMaintenance); got.Credentials != dest.Credentials {
		t.Errorf("maintenance credentials = %q, want the backup ones", got.Credentials)
	}
}

// TestForRole_RestURL checks that a rest destination's maintenance credentials
// can name another server, used for maintenance jobs only.
func TestForRole_RestURL(t *testing.T) {
	dest := &db.Destination{
		Type:                   "rest",
		Config:                 `{"url":"https://rest.example.com:8000/repo"}`,
		Credentials:            `{"user":"backup","password":"bp"}`,
		MaintenanceCredentials: `{"user":"admin","password":"ap","url":"https://rest.example.com:8001/repo"}`,
	}
	if got := BuildRepoURL(ForRole(dest, RoleBackup)); got != "rest:https://rest.example.com:8000/repo" {
		t.Errorf("backup repo URL = %q", got)
	}
	maint := ForRole(dest, RoleMaintenance)
	if got := BuildRepoURL(maint); got != "rest:https://rest.example.com:8001/repo" {
		t.Errorf("maintenance repo URL = %q", got)
	}
	if env := BuildEnv(maint); env["RESTIC_REST_USERNAME"] != "admin" || env["RESTIC_REST_PASSWORD"] != "ap" {
		t.Errorf("maintenance env = %v", env)
	}
	if got := MaintenanceCredentialHost(dest); got != "https://rest.example.com:8001" {
		t.Errorf("MaintenanceCredentialHost = %q", got)
	}

	// Without a url, the configured one is used.
	dest.MaintenanceCredentials = `{"user":"admin","password":"ap"}`
	if got := BuildRepoURL(ForRole(dest, RoleMaintenance)); got != "rest:https://rest.example.com:8000/repo" {
		t.Errorf("maintenance repo URL without url = %q", got)
	}
}

func TestValidateMaintenanceCredentials(t *testing.T) {
	tests := []struct {
		name     string
		destType string
		creds    string
		backup   string
		wantErr  error // nil: valid; errAny: any error
	}{
		{"s3 ok", "s3", maintenanceS3Creds, backupS3Creds, nil},
		{"s3 missing secret", "s3", `{"access_key":"K"}`, "", errAny},
		{"s3 same key", "s3", `{"access_key":"BACKUPKEY","secret_key":"other"}`, backupS3Creds, ErrMaintenanceCredentialsSame},
		{"rest user", "rest", `{"user":"admin","password":"p"}`, `{"user":"backup","password":"b"}`, nil},
		{"rest url only", "rest", `{"url":"https://rest.example.com:8001/repo"}`, "", nil},
		{"rest same user, same server", "rest", `{"user":"backup","password":"p"}`, `{"user":"backup","password":"b"}`, ErrMaintenanceCredentialsSame},
		{"rest same user, other server", "rest", `{"user":"backup","password":"p","url":"https://other.example.com/repo"}`, `{"user":"backup","password":"b"}`, nil},
		{"rest nothing", "rest", `{"password":"p"}`, "", errAny},
		{"rest bad url", "rest", `{"url":"ftp://x"}`, "", errAny},
		{"not an object", "s3", `[]`, "", errAny},
		{"sftp", "sftp", `{"password":"p"}`, "", ErrMaintenanceCredentialsType},
		{"local", "local", `{}`, "", ErrMaintenanceCredentialsType},
		{"rclone", "rclone", `{}`, "", ErrMaintenanceCredentialsType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateMaintenanceCredentials(tt.destType, tt.creds, tt.backup)
			switch {
			case tt.wantErr == nil && err != nil:
				t.Errorf("error = %v, want valid", err)
			case tt.wantErr == errAny && err == nil:
				t.Error("valid, want an error")
			case tt.wantErr != nil && tt.wantErr != errAny && !errors.Is(err, tt.wantErr):
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

var errAny = errors.New("any error")
