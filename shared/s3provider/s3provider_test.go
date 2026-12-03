package s3provider

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"math/big"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the GUI provider table")

// guiTable is the copy of Providers the GUI imports.
const guiTable = "../../gui/src/lib/s3Providers.json"

func marshalTable(t *testing.T) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(Providers, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

// TestGUITableUpToDate keeps the GUI's provider table in step with this one,
// so the form and the server validation never disagree.
func TestGUITableUpToDate(t *testing.T) {
	want := marshalTable(t)
	if *update {
		if err := os.WriteFile(guiTable, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(guiTable)
	if err != nil {
		t.Fatalf("read %s: %v", guiTable, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is out of date: run `go test ./s3provider -update` in shared", guiTable)
	}
}

func TestTableIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	dateRe := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	for _, p := range Providers {
		if p.ID == "" || p.Name == "" || seen[p.ID] {
			t.Errorf("provider %q: empty or duplicate id or name", p.ID)
		}
		seen[p.ID] = true
		switch p.Group {
		case GroupCloud, GroupSelfHosted, GroupOther:
		default:
			t.Errorf("%s: unknown group %q", p.ID, p.Group)
		}
		switch p.ObjectLock {
		case LockS3, LockProvider, LockNone, LockUnknown:
		default:
			t.Errorf("%s: unknown object lock %q", p.ID, p.ObjectLock)
		}
		if _, ok := bucketRules[p.BucketNames]; p.BucketNames != "" && !ok {
			t.Errorf("%s: unknown bucket naming rule %q", p.ID, p.BucketNames)
		}
		if p.BucketLookup == "" || !ValidBucketLookup(p.BucketLookup) {
			t.Errorf("%s: bucket lookup %q", p.ID, p.BucketLookup)
		}
		if !dateRe.MatchString(p.VerifiedOn) {
			t.Errorf("%s: verified_on %q", p.ID, p.VerifiedOn)
		}
		if len(p.EndpointPatterns) != len(p.Endpoints) {
			t.Errorf("%s: %d patterns for %d endpoints", p.ID, len(p.EndpointPatterns), len(p.Endpoints))
		}
		for _, url := range []string{p.DocsURL, p.KeysURL} {
			if url != "" && !strings.HasPrefix(url, "https://") {
				t.Errorf("%s: link %q is not https", p.ID, url)
			}
		}
		for _, c := range p.StorageClasses {
			if err := CheckStorageClass(c); err != nil {
				t.Errorf("%s: suggested storage class: %v", p.ID, err)
			}
		}
		if p.DefaultRegion != "" && len(p.Regions) > 0 {
			found := false
			for _, r := range p.Regions {
				found = found || r == p.DefaultRegion
			}
			if !found {
				t.Errorf("%s: default region %q is not in its region list", p.ID, p.DefaultRegion)
			}
		}
		// Every documented shape must match itself once its placeholders
		// are filled in.
		for _, shape := range p.Endpoints {
			region := "eu-central-1"
			if len(p.Regions) > 0 {
				region = p.Regions[0]
			}
			endpoint := strings.NewReplacer("{region}", region, "{account}", "abc123").Replace(shape)
			got, ok := p.MatchEndpoint("https://" + endpoint + "/")
			if !ok {
				t.Errorf("%s: shape %q does not match %q", p.ID, shape, endpoint)
			}
			if strings.Contains(shape, "{region}") && got != region {
				t.Errorf("%s: region of %q = %q, want %q", p.ID, endpoint, got, region)
			}
		}
	}
	if !seen[OtherID] {
		t.Errorf("the %q preset is missing", OtherID)
	}
}

func TestMatchEndpoint(t *testing.T) {
	tests := []struct {
		provider, endpoint string
		wantRegion         string
		wantOK             bool
	}{
		{"aws", "s3.amazonaws.com", "", true},
		{"aws", "s3.eu-west-3.amazonaws.com", "eu-west-3", true},
		{"aws", "https://S3.EU-WEST-3.amazonaws.com", "eu-west-3", true},
		{"aws", "s3.eu-west-3.amazonaws.com.evil.example", "", false},
		{"aws", "minio.local:9000", "", false},
		{"backblaze-b2", "s3.us-west-004.backblazeb2.com", "us-west-004", true},
		{"backblaze-b2", "api.backblazeb2.com", "", false},
		{"cloudflare-r2", "0123abcd.r2.cloudflarestorage.com", "", true},
		{"cloudflare-r2", "0123abcd.eu.r2.cloudflarestorage.com", "", true},
		{"cloudflare-r2", "r2.cloudflarestorage.com", "", false},
		{"hetzner", "fsn1.your-objectstorage.com", "fsn1", true},
		{"hetzner", "ash1.your-objectstorage.com", "", false},
		{"scaleway", "s3.nl-ams.scw.cloud", "nl-ams", true},
		{"oracle-oci", "ns1.compat.objectstorage.eu-frankfurt-1.oraclecloud.com", "eu-frankfurt-1", true},
		{"minio", "http://10.0.0.5:9000", "", true},
		{"other", "anything.example:1234", "", true},
	}
	for _, tt := range tests {
		p, ok := Lookup(tt.provider)
		if !ok {
			t.Fatalf("no provider %q", tt.provider)
		}
		region, ok := p.MatchEndpoint(tt.endpoint)
		if ok != tt.wantOK || region != tt.wantRegion {
			t.Errorf("%s %q: got (%q, %v), want (%q, %v)", tt.provider, tt.endpoint, region, ok, tt.wantRegion, tt.wantOK)
		}
	}
}

// TestCheckEndpoint holds the same cases as the endpoint shape test in
// gui/src/lib/s3Providers.test.ts: the pattern is written for both engines.
func TestCheckEndpoint(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"s3.example.com":              true,
		"https://s3.example.com":      true,
		"http://10.0.0.5:9000":        true,
		"HTTPS://S3.Example.com:443/": true,
		"minio_1:9000":                true,
		"[::1]:9000":                  true,
		"localhost":                   true,
		"not a url":                   false,
		"":                            false,
		"https://":                    false,
		"ftp://s3.example.com":        false,
		"s3.example.com:0":            false,
		"s3.example.com:70000":        false,
		"s3.example.com/bucket":       false,
		"https://user@s3.example.com": false,
		"s3..example.com":             false,
		"-s3.example.com":             false,
	} {
		if got := CheckEndpoint(endpoint) == nil; got != want {
			t.Errorf("CheckEndpoint(%q) ok = %v, want %v", endpoint, got, want)
		}
	}
}

func TestLookupEmptyIsOther(t *testing.T) {
	p, ok := Lookup("")
	if !ok || p.ID != OtherID {
		t.Fatalf("Lookup(\"\") = %v, %v", p, ok)
	}
	if _, ok := Lookup("nope"); ok {
		t.Fatal("unknown provider found")
	}
}

// testCA returns a self-signed CA certificate in PEM.
func testCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestCheckConfig(t *testing.T) {
	ca := testCA(t)
	base := func(kv ...string) map[string]string {
		m := map[string]string{"bucket": "my-backups", "endpoint": "s3.example.com"}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	tests := []struct {
		name    string
		cfg     map[string]string
		wantErr string
	}{
		{"legacy config without provider", base(), ""},
		{"legacy upper-case bucket name stays valid", base("bucket", "My-Bucket"), ""},
		{"legacy underscore bucket name", base("bucket", "My_Bucket"), "not a valid bucket name for Other S3-compatible"},
		{"unknown provider", base("provider", "acme"), "not a known S3 provider"},
		{"all options", base("bucket_lookup", "path", "storage_class", "STANDARD_IA", "list_objects_v1", "true", "ca_cert", ca), ""},
		{"bad bucket lookup", base("bucket_lookup", "vhost"), "bucket_lookup"},
		{"bad list objects v1", base("list_objects_v1", "yes"), "list_objects_v1"},
		{"lower-case storage class", base("storage_class", "standard"), "upper-case"},
		{"storage class injection", base("storage_class", "STANDARD -o s3.unsafe-anonymous-auth=true"), "upper-case"},
		{"archive storage class", base("storage_class", "DEEP_ARCHIVE"), "archive class"},
		{"garbage CA", base("ca_cert", "not a cert"), "PEM certificates"},
		{"private key as CA", base("ca_cert", "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"), "only certificates"},
		{"CA with trailing junk", base("ca_cert", ca+"junk"), "PEM certificates"},
		{"oversized CA", base("ca_cert", strings.Repeat(ca, 200)), "must not exceed"},
		{"b2 ok", base("provider", "backblaze-b2", "bucket", "Backups-2026", "endpoint", "s3.us-west-004.backblazeb2.com", "region", "us-west-004"), ""},
		{"b2 wrong endpoint", base("provider", "backblaze-b2", "bucket", "backups-2026"), "does not match the endpoints of Backblaze B2"},
		{"b2 region mismatch", base("provider", "backblaze-b2", "bucket", "backups-2026", "endpoint", "s3.us-west-004.backblazeb2.com", "region", "eu-central-003"), "does not match the region of the endpoint"},
		{"b2 short bucket", base("provider", "backblaze-b2", "bucket", "bkp", "endpoint", "s3.us-west-004.backblazeb2.com"), "not a valid bucket name for Backblaze B2"},
		{"b2 reserved prefix", base("provider", "backblaze-b2", "bucket", "b2-backups", "endpoint", "s3.us-west-004.backblazeb2.com"), "not a valid bucket name for Backblaze B2"},
		{"aws upper-case bucket", base("provider", "aws", "bucket", "MyBackups", "endpoint", "s3.amazonaws.com"), "not a valid bucket name for Amazon S3"},
		{"aws double dot", base("provider", "aws", "bucket", "my..backups", "endpoint", "s3.amazonaws.com"), "not a valid bucket name for Amazon S3"},
		{"r2 ok", base("provider", "cloudflare-r2", "endpoint", "https://abc.r2.cloudflarestorage.com", "region", "auto"), ""},
		{"r2 wrong region", base("provider", "cloudflare-r2", "endpoint", "abc.r2.cloudflarestorage.com", "region", "us-east-1"), "must be one of auto"},
		{"hetzner region not in list", base("provider", "hetzner", "endpoint", "fsn1.your-objectstorage.com", "region", "ash1"), "must be one of"},
		{"minio any host", base("provider", "minio", "endpoint", "http://nas.lan:9000", "bucket", "backups"), ""},
		{"minio bucket checked", base("provider", "minio", "endpoint", "http://nas.lan:9000", "bucket", "Bad_Bucket"), "not a valid bucket name for MinIO"},
		{"garage bucket checked", base("provider", "garage", "endpoint", "garage:3900", "bucket", "Bad_Bucket"), "not a valid bucket name for Garage"},
		{"ceph IP-shaped bucket", base("provider", "ceph", "endpoint", "rgw.example.com", "bucket", "192.168.1.10"), "not a valid bucket name for Ceph RGW"},
		{"seaweedfs endpoint checked", base("provider", "seaweedfs", "endpoint", "not a url"), "config.endpoint must be a host name"},
		{"other endpoint checked", base("provider", "other", "endpoint", "not a url"), "config.endpoint must be a host name"},
		{"other bucket checked", base("provider", "other", "bucket", "Bad_Bucket"), "not a valid bucket name for Other S3-compatible"},
		{"legacy endpoint checked", base("endpoint", "https://s3.example.com/some/path"), "config.endpoint must be a host name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckConfig(tt.cfg)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
