package restic

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// MaxLimitKiB is the largest transfer rate limit accepted, in KiB/s
// (10 GiB/s). Anything faster is no limit in practice. The server's policy
// validation uses the same bound.
const MaxLimitKiB = 10 * 1024 * 1024

// Limits caps the transfer rates of a restic command, in KiB/s, as restic's
// global --limit-upload and --limit-download flags do. 0 means no limit.
//
// restic applies them to every backend it opens, including rclone (it wraps
// the stdio connection to "rclone serve restic"), so SFTP and rclone
// destinations need no rclone --bwlimit on top.
type Limits struct {
	UploadKiB   int
	DownloadKiB int
}

// Or returns l with each unset (0) direction taken from fallback.
func (l Limits) Or(fallback Limits) Limits {
	if l.UploadKiB == 0 {
		l.UploadKiB = fallback.UploadKiB
	}
	if l.DownloadKiB == 0 {
		l.DownloadKiB = fallback.DownloadKiB
	}
	return l
}

// args returns restic's global flags for l; nothing for an unset direction.
func (l Limits) args() []string {
	var args []string
	if l.UploadKiB > 0 {
		args = append(args, "--limit-upload", strconv.Itoa(l.UploadKiB))
	}
	if l.DownloadKiB > 0 {
		args = append(args, "--limit-download", strconv.Itoa(l.DownloadKiB))
	}
	return args
}

// rateUnits maps the unit suffixes ParseRate accepts, lower case and without
// a trailing "/s", to their size in KiB. They are binary units, as in restic
// and rclone: "M" is MiB, not 1000 KB.
var rateUnits = map[string]float64{
	"":    1,
	"k":   1,
	"kb":  1,
	"kib": 1,
	"m":   1024,
	"mb":  1024,
	"mib": 1024,
	"g":   1024 * 1024,
	"gb":  1024 * 1024,
	"gib": 1024 * 1024,
}

// ParseRate reads a transfer rate such as "512", "512KiB", "10M" or
// "1.5 MiB/s" and returns it in KiB/s. A bare number is KiB/s, like restic's
// own flags. Empty, "0" and "off" mean no limit and return 0. A rate below
// 1 KiB/s or above MaxLimitKiB is an error.
func ParseRate(s string) (int, error) {
	v := strings.ToLower(strings.TrimSpace(s))
	if v == "" || v == "off" {
		return 0, nil
	}
	v = strings.TrimSpace(strings.TrimSuffix(v, "/s"))
	split := strings.IndexFunc(v, func(r rune) bool {
		return (r < '0' || r > '9') && r != '.'
	})
	number, unit := v, ""
	if split >= 0 {
		number, unit = v[:split], strings.TrimSpace(v[split:])
	}
	factor, ok := rateUnits[unit]
	if !ok {
		return 0, fmt.Errorf("invalid rate %q: unknown unit %q (use KiB, MiB or GiB)", s, unit)
	}
	n, err := strconv.ParseFloat(number, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("invalid rate %q: expected a number with an optional unit, such as 512KiB or 10MiB", s)
	}
	if n == 0 {
		return 0, nil
	}
	kib := math.Round(n * factor)
	if kib < 1 {
		return 0, fmt.Errorf("invalid rate %q: below 1 KiB/s", s)
	}
	if kib > MaxLimitKiB {
		return 0, fmt.Errorf("invalid rate %q: above the maximum of 10 GiB/s", s)
	}
	return int(kib), nil
}

// SetDefaultLimits sets the agent-wide transfer rate limits. They apply to
// every restic command run against a destination that is not local, for each
// direction the destination's own Limits leave unset. Call it before the
// wrapper is used.
func (w *Wrapper) SetDefaultLimits(l Limits) {
	w.defaultLimits = l
}

// limitsFor returns the limits a restic command against dest runs with:
// dest.Limits, completed with the agent default unless dest is a local
// disk, which is not the network link the default protects.
func (w *Wrapper) limitsFor(dest Destination) Limits {
	if dest.Type == DestLocal {
		return dest.Limits
	}
	return dest.Limits.Or(w.defaultLimits)
}
