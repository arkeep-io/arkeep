// Package s3provider holds the S3 provider presets of the destination form
// and the rules for the S3 options a destination can set. The server
// validates destinations with it, the agent checks the options again before
// turning them into restic flags, and the GUI reads the same table from
// gui/src/lib/s3Providers.json, which TestGUITableUpToDate keeps in sync
// (regenerate it with `go test ./s3provider -update`).
//
// Provider facts drift: each row carries the date it was last checked
// against the provider's documentation, and the table only holds what the
// form needs (endpoint shape, regions, bucket naming, Object Lock support).
package s3provider

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Groups of the provider picker.
const (
	GroupCloud      = "cloud"
	GroupSelfHosted = "self_hosted"
	GroupOther      = "other"
)

// Object Lock support of a provider.
const (
	// LockS3 is the S3 Object Lock API (governance and/or compliance mode).
	LockS3 = "s3"
	// LockProvider is a provider-specific immutability feature that is not
	// reachable through the S3 Object Lock API.
	LockProvider = "provider"
	// LockNone means the provider offers no object immutability.
	LockNone = "none"
	// LockUnknown means the provider's documentation does not say.
	LockUnknown = "unknown"
)

// Bucket naming rules.
const (
	// BucketNamesDNS is the AWS rule most providers follow: 3 to 63
	// lowercase letters, digits, dots and hyphens, starting and ending with
	// a letter or digit.
	BucketNamesDNS = "dns"
	// BucketNamesNoDots is the DNS rule without dots.
	BucketNamesNoDots = "no_dots"
	// BucketNamesB2 is Backblaze's rule: 6 to 63 letters, digits and
	// hyphens, not starting with "b2-".
	BucketNamesB2 = "b2"
	// BucketNamesCompatible is the rule of Other S3-compatible: the DNS rule
	// with upper-case letters allowed, because destinations saved before the
	// presets existed are Other and may point at a provider that accepts
	// them (Backblaze B2 does).
	BucketNamesCompatible = "compatible"
)

// Bucket lookup styles of restic's s3 backend (-o s3.bucket-lookup).
const (
	BucketLookupAuto = "auto"
	BucketLookupPath = "path"
	BucketLookupDNS  = "dns"
)

// OtherID is the preset for any S3-compatible endpoint: no endpoint shape or
// region list, and the lenient BucketNamesCompatible rule. Its endpoint must
// still be a host[:port] or an http(s) URL of one (CheckEndpoint).
const OtherID = "other"

// MaxCACertSize bounds the custom CA bundle of a destination.
const MaxCACertSize = 64 << 10

// Variables the server sends in a destination's env to carry the S3 options
// to the agent. They are not environment variables for restic: like
// ARKEEP_SFTP_KNOWN_HOSTS, the agent consumes them, checks the values again
// and turns them into "-o s3.*" flags (and RESTIC_CACERT pointing at a
// private file), so a destination can never set a free-form restic option.
const (
	EnvBucketLookup  = "ARKEEP_S3_BUCKET_LOOKUP"
	EnvStorageClass  = "ARKEEP_S3_STORAGE_CLASS"
	EnvListObjectsV1 = "ARKEEP_S3_LIST_OBJECTS_V1"
	EnvCACert        = "ARKEEP_S3_CA_CERT"
)

// Provider is one preset of the S3 destination form.
type Provider struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Group string `json:"group"`
	// Endpoints are the endpoint shapes the provider documents, with the
	// placeholders {region} and {account}. Empty means any endpoint:
	// self-hosted servers and providers that hand out per-account hosts.
	Endpoints []string `json:"endpoints"`
	// EndpointPatterns holds one regular expression per entry of Endpoints,
	// in a syntax Go and JavaScript share. It matches a lowercased endpoint
	// with or without an http(s) scheme; capture group 1, when the shape
	// has a {region}, is the region. Filled in by init.
	EndpointPatterns []string `json:"endpoint_patterns"`
	// Regions is the fixed list of regions, when the provider has one.
	Regions []string `json:"regions"`
	// DefaultRegion is filled in when the user picks the provider.
	DefaultRegion string `json:"default_region"`
	// BucketLookup is the bucket lookup style restic should use.
	BucketLookup string `json:"bucket_lookup"`
	// BucketNames is the bucket naming rule, empty for none.
	BucketNames string `json:"bucket_names"`
	// ObjectLock is the provider's Object Lock support (LockS3...).
	ObjectLock string `json:"object_lock"`
	// ObjectLockAtCreation reports that Object Lock can only be enabled
	// when the bucket is created.
	ObjectLockAtCreation bool `json:"object_lock_at_creation"`
	// MinStorageDays is the minimum storage duration of the default storage
	// class: deleting younger data is still billed. 0 when there is none.
	MinStorageDays int `json:"min_storage_days"`
	// StorageClasses lists the storage classes worth suggesting.
	StorageClasses []string `json:"storage_classes"`
	// DocsURL documents the provider's S3 API, KeysURL its access keys.
	DocsURL string `json:"docs_url"`
	KeysURL string `json:"keys_url"`
	// VerifiedOn is the date the row was last checked (YYYY-MM-DD).
	VerifiedOn string `json:"verified_on"`

	endpointRes []*regexp.Regexp
}

// verifiedOn is the date every row below was checked against the provider's
// documentation.
const verifiedOn = "2026-12-03"

// Providers is the preset table, in picker order within each group. The
// rows carry facts only; the GUI holds the translated notes, keyed by ID.
var Providers = []Provider{
	{
		ID: "aws", Name: "Amazon S3", Group: GroupCloud,
		Endpoints:    []string{"s3.{region}.amazonaws.com", "s3-{region}.amazonaws.com", "s3.dualstack.{region}.amazonaws.com", "s3.amazonaws.com"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock:     LockS3,
		StorageClasses: []string{"STANDARD", "STANDARD_IA", "ONEZONE_IA", "INTELLIGENT_TIERING", "GLACIER_IR"},
		DocsURL:        "https://docs.aws.amazon.com/AmazonS3/latest/userguide/object-lock.html",
		KeysURL:        "https://console.aws.amazon.com/iam/home#/security_credentials",
	},
	{
		ID: "backblaze-b2", Name: "Backblaze B2", Group: GroupCloud,
		Endpoints:    []string{"s3.{region}.backblazeb2.com"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesB2,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://www.backblaze.com/docs/cloud-storage-s3-compatible-api",
		KeysURL: "https://www.backblaze.com/docs/cloud-storage-application-key-capabilities",
	},
	{
		ID: "cloudflare-r2", Name: "Cloudflare R2", Group: GroupCloud,
		Endpoints: []string{
			"{account}.r2.cloudflarestorage.com",
			"{account}.eu.r2.cloudflarestorage.com",
			"{account}.fedramp.r2.cloudflarestorage.com",
		},
		Regions: []string{"auto"}, DefaultRegion: "auto",
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesNoDots,
		ObjectLock:     LockProvider,
		StorageClasses: []string{"STANDARD", "STANDARD_IA"},
		DocsURL:        "https://developers.cloudflare.com/r2/api/s3/api/",
		KeysURL:        "https://developers.cloudflare.com/r2/api/tokens/",
	},
	{
		ID: "wasabi", Name: "Wasabi", Group: GroupCloud,
		Endpoints:    []string{"s3.{region}.wasabisys.com", "s3.wasabisys.com"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		MinStorageDays: 90,
		DocsURL:        "https://docs.wasabi.com/docs/how-do-i-use-object-lock",
		KeysURL:        "https://docs.wasabi.com/docs/creating-a-user-account-and-access-key",
	},
	{
		ID: "hetzner", Name: "Hetzner Object Storage", Group: GroupCloud,
		Endpoints: []string{"{region}.your-objectstorage.com"},
		Regions:   []string{"fsn1", "nbg1", "hel1"},
		// Hetzner documents virtual-hosted style requests.
		BucketLookup: BucketLookupDNS, BucketNames: BucketNamesNoDots,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://docs.hetzner.com/storage/object-storage/overview/",
		KeysURL: "https://docs.hetzner.com/storage/object-storage/getting-started/generating-s3-keys/",
	},
	{
		ID: "scaleway", Name: "Scaleway Object Storage", Group: GroupCloud,
		Endpoints:    []string{"s3.{region}.scw.cloud"},
		Regions:      []string{"fr-par", "nl-ams", "pl-waw", "it-mil"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		StorageClasses: []string{"STANDARD", "ONEZONE_IA"},
		DocsURL:        "https://www.scaleway.com/en/docs/object-storage/how-to/use-object-lock/",
		KeysURL:        "https://www.scaleway.com/en/docs/iam/how-to/create-api-keys/",
	},
	{
		ID: "ovhcloud", Name: "OVHcloud Object Storage", Group: GroupCloud,
		Endpoints:    []string{"s3.{region}.io.cloud.ovh.net"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://docs.ovhcloud.com/en/guides/storage-and-backup/object-storage/s3-managing-object-lock",
		KeysURL: "https://help.ovhcloud.com/csm/en-public-cloud-storage-s3-identity-access-management",
	},
	{
		ID: "idrive-e2", Name: "IDrive e2", Group: GroupCloud,
		// Each account gets its own per-region host, shown in the dashboard.
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://www.idrive.com/s3-storage-e2/faq-object-lock",
		KeysURL: "https://www.idrive.com/s3-storage-e2/faq-access-keys",
	},
	{
		ID: "digitalocean", Name: "DigitalOcean Spaces", Group: GroupCloud,
		Endpoints:    []string{"{region}.digitaloceanspaces.com"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesNoDots,
		ObjectLock: LockNone,
		DocsURL:    "https://docs.digitalocean.com/products/spaces/reference/s3-compatibility/",
		KeysURL:    "https://docs.digitalocean.com/products/spaces/how-to/manage-access/",
	},
	{
		ID: "storj", Name: "Storj", Group: GroupCloud,
		Endpoints:    []string{"gateway.storjshare.io"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock:     LockS3,
		MinStorageDays: 30,
		DocsURL:        "https://storj.dev/dcs/api/s3/object-lock",
		KeysURL:        "https://storj.dev/dcs/access",
	},
	{
		ID: "exoscale", Name: "Exoscale SOS", Group: GroupCloud,
		Endpoints:    []string{"sos-{region}.exo.io"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://community.exoscale.com/product/storage/object-storage/",
		KeysURL: "https://community.exoscale.com/product/iam/",
	},
	{
		ID: "akamai-linode", Name: "Akamai (Linode) Object Storage", Group: GroupCloud,
		Endpoints:    []string{"{region}.linodeobjects.com"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://techdocs.akamai.com/cloud-computing/docs/protect-data-with-object-lock",
		KeysURL: "https://techdocs.akamai.com/cloud-computing/docs/manage-access-keys",
	},
	{
		ID: "ibm-cos", Name: "IBM Cloud Object Storage", Group: GroupCloud,
		Endpoints:    []string{"s3.{region}.cloud-object-storage.appdomain.cloud"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3,
		DocsURL:    "https://cloud.ibm.com/docs/cloud-object-storage?topic=cloud-object-storage-ol-overview",
		KeysURL:    "https://cloud.ibm.com/docs/cloud-object-storage?topic=cloud-object-storage-uhc-hmac-credentials-main",
	},
	{
		ID: "gcs", Name: "Google Cloud Storage (S3 interoperability)", Group: GroupCloud,
		Endpoints: []string{"storage.googleapis.com"},
		Regions:   []string{"auto"}, DefaultRegion: "auto",
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockProvider,
		DocsURL:    "https://cloud.google.com/storage/docs/interoperability",
		KeysURL:    "https://cloud.google.com/storage/docs/authentication/managing-hmackeys",
	},
	{
		ID: "oracle-oci", Name: "Oracle Cloud Object Storage", Group: GroupCloud,
		Endpoints: []string{
			"{account}.compat.objectstorage.{region}.oci.customer-oci.com",
			"{account}.compat.objectstorage.{region}.oraclecloud.com",
		},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesNoDots,
		ObjectLock: LockProvider,
		DocsURL:    "https://docs.oracle.com/en-us/iaas/Content/Object/Tasks/s3compatibleapi.htm",
		KeysURL:    "https://docs.oracle.com/en-us/iaas/Content/Identity/access/managing-user-credentials.htm",
	},
	{
		ID: "tencent-cos", Name: "Tencent Cloud COS", Group: GroupCloud,
		Endpoints: []string{"cos.{region}.myqcloud.com"},
		// Buckets created since 2024-01-01 only answer virtual-hosted requests.
		BucketLookup: BucketLookupDNS, BucketNames: BucketNamesNoDots,
		ObjectLock: LockS3,
		DocsURL:    "https://www.tencentcloud.com/document/product/436/40134",
		KeysURL:    "https://www.tencentcloud.com/document/product/598/32675",
	},
	{
		ID: "alibaba-oss", Name: "Alibaba Cloud OSS", Group: GroupCloud,
		Endpoints: []string{"oss-{region}.aliyuncs.com"},
		// OSS only accepts virtual-hosted requests.
		BucketLookup: BucketLookupDNS, BucketNames: BucketNamesNoDots,
		ObjectLock: LockProvider,
		DocsURL:    "https://www.alibabacloud.com/help/en/oss/developer-reference/compatibility-with-amazon-s3",
		KeysURL:    "https://www.alibabacloud.com/help/en/ram/user-guide/create-an-accesskey-pair",
	},
	{
		ID: "synology-c2", Name: "Synology C2 Object", Group: GroupCloud,
		Endpoints:    []string{"{region}.s3.synologyc2.net"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockUnknown,
		DocsURL:    "https://kb.synology.com/en-global/C2/tutorial/how_to_use_C2_Object",
		KeysURL:    "https://kb.synology.com/en-global/C2/tutorial/how_to_use_C2_Object",
	},
	{
		ID: "impossible-cloud", Name: "Impossible Cloud", Group: GroupCloud,
		Endpoints:    []string{"{region}.storage.impossibleapi.net"},
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3,
		DocsURL:    "https://docs.impossiblecloud.com/impossible-cloud-help/impossible-cloud-storage-guide/buckets-and-objects/versioning-and-object-lock",
		KeysURL:    "https://docs.impossiblecloud.com/",
	},
	{
		ID: "contabo", Name: "Contabo Object Storage", Group: GroupCloud,
		Endpoints:    []string{"{region}.contabostorage.com"},
		BucketLookup: BucketLookupPath, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://docs.contabo.com/docs/storage/object-storage/",
		KeysURL: "https://docs.contabo.com/docs/storage/object-storage/",
	},
	{
		ID: "filebase", Name: "Filebase", Group: GroupCloud,
		Endpoints: []string{"s3.filebase.io"},
		Regions:   []string{"auto", "us-east-1"}, DefaultRegion: "auto",
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesNoDots,
		ObjectLock: LockNone,
		DocsURL:    "https://filebase.com/docs/s3-api/compatibility-matrix",
		KeysURL:    "https://docs.filebase.com/",
	},
	{
		ID: "minio", Name: "MinIO", Group: GroupSelfHosted,
		DefaultRegion: "us-east-1",
		BucketLookup:  BucketLookupPath, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://github.com/minio/minio",
	},
	{
		ID: "garage", Name: "Garage", Group: GroupSelfHosted,
		DefaultRegion: "garage",
		BucketLookup:  BucketLookupPath, BucketNames: BucketNamesDNS,
		ObjectLock: LockNone,
		DocsURL:    "https://garagehq.deuxfleurs.fr/documentation/reference-manual/s3-compatibility/",
	},
	{
		ID: "seaweedfs", Name: "SeaweedFS", Group: GroupSelfHosted,
		BucketLookup: BucketLookupPath, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3, ObjectLockAtCreation: true,
		DocsURL: "https://github.com/seaweedfs/seaweedfs/wiki/S3-Object-Lock-and-Retention",
	},
	{
		ID: "ceph", Name: "Ceph RGW", Group: GroupSelfHosted,
		BucketLookup: BucketLookupPath, BucketNames: BucketNamesDNS,
		ObjectLock: LockS3,
		DocsURL:    "https://docs.ceph.com/en/latest/radosgw/s3/",
	},
	{
		ID: OtherID, Name: "Other S3-compatible", Group: GroupOther,
		BucketLookup: BucketLookupAuto, BucketNames: BucketNamesCompatible,
		ObjectLock: LockUnknown,
	},
}

var byID = map[string]*Provider{}

// Lookup returns the preset with the given id. An empty id is OtherID:
// destinations saved before presets existed carry none.
func Lookup(id string) (*Provider, bool) {
	if strings.TrimSpace(id) == "" {
		id = OtherID
	}
	p, ok := byID[id]
	return p, ok
}

// Placeholder patterns. A region or account is one DNS label.
const (
	labelPattern  = `[a-z0-9](?:[a-z0-9-]*[a-z0-9])?`
	regionPattern = `(` + labelPattern + `)`
)

func init() {
	for i := range Providers {
		p := &Providers[i]
		p.VerifiedOn = verifiedOn
		// Empty lists are written to the GUI table as [], not null.
		for _, list := range []*[]string{&p.Endpoints, &p.Regions, &p.StorageClasses} {
			if *list == nil {
				*list = []string{}
			}
		}
		p.EndpointPatterns = make([]string, 0, len(p.Endpoints))
		for _, e := range p.Endpoints {
			pattern := endpointPattern(e, p.Regions)
			p.EndpointPatterns = append(p.EndpointPatterns, pattern)
			p.endpointRes = append(p.endpointRes, regexp.MustCompile(pattern))
		}
		byID[p.ID] = p
	}
}

// endpointPattern turns an endpoint shape into a regular expression that
// matches it with or without an http(s) scheme and a trailing slash.
func endpointPattern(shape string, regions []string) string {
	region := regionPattern
	if len(regions) > 0 {
		quoted := make([]string, len(regions))
		for i, r := range regions {
			quoted[i] = regexp.QuoteMeta(r)
		}
		region = `(` + strings.Join(quoted, "|") + `)`
	}
	body := regexp.QuoteMeta(shape)
	// QuoteMeta escapes the braces of the placeholders.
	body = strings.ReplaceAll(body, `\{region\}`, region)
	body = strings.ReplaceAll(body, `\{account\}`, `(?:`+labelPattern+`)`)
	return `^(?:https?://)?` + body + `/?$`
}

// MatchEndpoint reports whether endpoint has one of the provider's shapes
// and, when that shape carries the region, returns it. A provider without
// shapes matches any endpoint.
func (p *Provider) MatchEndpoint(endpoint string) (region string, ok bool) {
	if len(p.endpointRes) == 0 {
		return "", true
	}
	e := strings.ToLower(strings.TrimSpace(endpoint))
	for _, re := range p.endpointRes {
		if m := re.FindStringSubmatch(e); m != nil {
			if len(m) > 1 {
				return m[1], true
			}
			return "", true
		}
	}
	return "", false
}

var bucketRules = map[string]struct {
	re   *regexp.Regexp
	text string
}{
	BucketNamesDNS: {
		regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`),
		"3 to 63 lowercase letters, digits, dots and hyphens, starting and ending with a letter or digit",
	},
	BucketNamesNoDots: {
		regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`),
		"3 to 63 lowercase letters, digits and hyphens, starting and ending with a letter or digit",
	},
	BucketNamesB2: {
		regexp.MustCompile(`^[A-Za-z0-9-]{6,63}$`),
		`6 to 63 letters, digits and hyphens, not starting with "b2-"`,
	},
	BucketNamesCompatible: {
		regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{1,61}[A-Za-z0-9]$`),
		"3 to 63 letters, digits, dots and hyphens, starting and ending with a letter or digit, not an IP address",
	},
}

// ipv4Re matches a name formatted as an IPv4 address, which S3 refuses as a
// bucket name.
var ipv4Re = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`)

// CheckBucketName checks bucket against the provider's naming rule.
func (p *Provider) CheckBucketName(bucket string) error {
	rule, ok := bucketRules[p.BucketNames]
	if !ok {
		return nil
	}
	valid := rule.re.MatchString(bucket) && !strings.Contains(bucket, "..") && !ipv4Re.MatchString(bucket)
	if p.BucketNames == BucketNamesB2 && strings.HasPrefix(strings.ToLower(bucket), "b2-") {
		valid = false
	}
	if !valid {
		return fmt.Errorf("config.bucket is not a valid bucket name for %s: use %s", p.Name, rule.text)
	}
	return nil
}

// EndpointPattern is the shape every S3 endpoint must have, whatever the
// provider: an optional http(s) scheme, then a host name, an IPv4 address or
// a bracketed IPv6 address, an optional port, and at most a trailing slash.
// It is matched against the lowercased endpoint and written in a syntax Go
// and JavaScript share: gui/src/lib/s3Providers.ts holds the same pattern.
// Host labels may carry underscores, as container and service names do.
const EndpointPattern = `^(?:https?://)?(?:\[[0-9a-f:.]+\]|[a-z0-9_](?:[a-z0-9_-]*[a-z0-9_])?(?:\.[a-z0-9_](?:[a-z0-9_-]*[a-z0-9_])?)*)(?::([0-9]{1,5}))?/?$`

var endpointRe = regexp.MustCompile(EndpointPattern)

// CheckEndpoint checks that endpoint is a host[:port], or an http(s) URL of
// one, as restic's s3 backend takes it: no spaces, path, query or
// credentials, and a port between 1 and 65535.
func CheckEndpoint(endpoint string) error {
	m := endpointRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(endpoint)))
	if m != nil && m[1] != "" {
		if port, err := strconv.Atoi(m[1]); err != nil || port < 1 || port > 65535 {
			m = nil
		}
	}
	if m == nil {
		return errors.New("config.endpoint must be a host name or address with an optional port, or an http(s) URL of one, such as https://s3.example.com:9000")
	}
	return nil
}

// ValidBucketLookup reports whether v is a bucket lookup style restic
// accepts. Empty means restic's default (auto).
func ValidBucketLookup(v string) bool {
	return v == "" || v == BucketLookupAuto || v == BucketLookupPath || v == BucketLookupDNS
}

var storageClassRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// archiveClasses are the storage classes restic cannot read back without
// its experimental s3-restore feature, which Arkeep does not enable: a
// check, restore or prune would fail on them.
var archiveClasses = []string{"GLACIER", "DEEP_ARCHIVE"}

// CheckStorageClass checks an S3 storage class (empty: the bucket default).
// The value becomes a restic option, so only an upper-case identifier is
// accepted.
func CheckStorageClass(v string) error {
	if v == "" {
		return nil
	}
	if !storageClassRe.MatchString(v) {
		return errors.New("config.storage_class must be an upper-case storage class name such as STANDARD_IA")
	}
	if slices.Contains(archiveClasses, v) {
		return fmt.Errorf("config.storage_class %s is an archive class: restic cannot read it back for checks, restores or prune", v)
	}
	return nil
}

// CheckCACert checks a custom CA bundle: PEM certificates only, at most
// MaxCACertSize bytes. Empty means the system trust store.
func CheckCACert(bundle string) error {
	if strings.TrimSpace(bundle) == "" {
		return nil
	}
	if len(bundle) > MaxCACertSize {
		return fmt.Errorf("config.ca_cert must not exceed %d bytes", MaxCACertSize)
	}
	rest := []byte(bundle)
	certs := 0
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return fmt.Errorf("config.ca_cert must hold only certificates, found a %q block", block.Type)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Errorf("config.ca_cert holds an invalid certificate: %w", err)
		}
		certs++
	}
	if certs == 0 || strings.TrimSpace(string(rest)) != "" {
		return errors.New("config.ca_cert must be one or more PEM certificates (-----BEGIN CERTIFICATE-----)")
	}
	return nil
}

// CheckConfig checks the S3 settings of a destination Config: the options
// every S3 destination may set and, when a provider preset is chosen, the
// endpoint, region and bucket name against that provider. The caller has
// already checked that bucket and endpoint are present.
func CheckConfig(cfg map[string]string) error {
	p, ok := Lookup(cfg["provider"])
	if !ok {
		return fmt.Errorf("config.provider %q is not a known S3 provider", cfg["provider"])
	}
	if !ValidBucketLookup(cfg["bucket_lookup"]) {
		return errors.New("config.bucket_lookup must be auto, path or dns")
	}
	if v := cfg["list_objects_v1"]; v != "" && v != "true" && v != "false" {
		return errors.New(`config.list_objects_v1 must be "true" or "false"`)
	}
	if err := CheckStorageClass(cfg["storage_class"]); err != nil {
		return err
	}
	if err := CheckCACert(cfg["ca_cert"]); err != nil {
		return err
	}

	if err := p.CheckBucketName(strings.Trim(strings.TrimSpace(cfg["bucket"]), "/")); err != nil {
		return err
	}
	if err := CheckEndpoint(cfg["endpoint"]); err != nil {
		return err
	}
	endpointRegion, ok := p.MatchEndpoint(cfg["endpoint"])
	if !ok {
		return fmt.Errorf("config.endpoint does not match the endpoints of %s (expected %s); choose %q for a custom endpoint",
			p.Name, strings.Join(p.Endpoints, " or "), "Other S3-compatible")
	}
	region := strings.TrimSpace(cfg["region"])
	if region != "" && len(p.Regions) > 0 && !slices.Contains(p.Regions, region) {
		return fmt.Errorf("config.region must be one of %s for %s", strings.Join(p.Regions, ", "), p.Name)
	}
	if region != "" && endpointRegion != "" && region != endpointRegion {
		return fmt.Errorf("config.region %q does not match the region of the endpoint (%s)", region, endpointRegion)
	}
	return nil
}
