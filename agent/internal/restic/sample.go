package restic

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// maxSampleFiles caps the files of one sample. Each is an --include of the
	// restore, which restic compares with every node of the snapshot: 200 of
	// them take 25 seconds on a snapshot of 235,000 files, 50 take 9.
	maxSampleFiles = 100
	// maxSampleArgBytes caps the length of those paths together: a Windows
	// command line holds 32,767 characters.
	maxSampleArgBytes = 24_000
)

// SampleFile is one regular file of a snapshot.
type SampleFile struct {
	Path string
	Size int64
}

// SnapshotSample is a random selection of a snapshot's files for a restore
// test (ADR 0033).
type SnapshotSample struct {
	Files []SampleFile
	// Bytes is the size of Files together.
	Bytes int64
	// TotalFiles counts the regular files of the snapshot.
	TotalFiles int64
	// MissingPaths are source paths recorded in the snapshot that it does not
	// contain. EmptyPaths are those without a single regular file.
	MissingPaths []string
	EmptyPaths   []string
	// UntestedPaths are source paths with files, none of which fits the limits
	// of the sample.
	UntestedPaths []string
}

// SampleSnapshot lists snapshotID and picks files of at most maxBytes
// together: at least one of every source path, then others at random, so that
// successive tests reach different files. Half of those are drawn in proportion
// to their size: most files are small, and drawing them all alike would hardly
// ever reach the few that hold most of the data. The listing is streamed, and
// only the candidates are kept in memory.
func (w *Wrapper) SampleSnapshot(ctx context.Context, dest Destination, snapshotID string, maxBytes int64) (*SnapshotSample, error) {
	cmd := w.buildCmd(ctx, dest, []string{"ls", "--json", "--no-lock", "--", snapshotID})
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("restic: failed to open stdout pipe: %w", err)
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("restic: failed to start: %w", err)
	}
	s, readErr := readSample(stdout, maxBytes, runtime.GOOS)
	if readErr != nil {
		killAndWait(cmd)
		// restic's own error (an unknown snapshot, a wrong password) explains
		// an empty listing better than the parser's.
		if msg := strings.TrimSpace(stderrBuf.String()); msg != "" && ctx.Err() == nil {
			return nil, commandError(readErr, msg)
		}
		return nil, readErr
	}
	if err := cmd.Wait(); err != nil {
		return nil, commandError(err, stderrBuf.String())
	}
	return s.pick(), nil
}

// sourceSample collects the candidates of one source path.
type sourceSample struct {
	path  string // as restic lists it
	seen  bool   // the snapshot contains the path
	files int64  // the regular files below path
	// smallest is the smallest non-empty file, or an empty one if there is
	// nothing else. nil when no file can be selected (see restorableAlone).
	smallest *SampleFile
	// uniform and bySize are random draws of the non-empty files within the
	// size limit: each file alike, and in proportion to its size.
	uniform, bySize draw
}

// draw is a weighted random sample without replacement of a stream of files
// (Efraimidis and Spirakis, algorithm A-ES), in the order they were drawn.
type draw []drawnFile

type drawnFile struct {
	SampleFile
	key float64
}

func (d *draw) add(f SampleFile, weight float64) {
	key := math.Log(randomFraction()) / weight
	i, _ := slices.BinarySearchFunc(*d, key, func(e drawnFile, k float64) int { return cmp.Compare(k, e.key) })
	if i >= maxSampleFiles {
		return
	}
	*d = slices.Insert(*d, i, drawnFile{f, key})
	if len(*d) > maxSampleFiles {
		*d = (*d)[:maxSampleFiles]
	}
}

// randomFraction returns a random number in (0, 1].
func randomFraction() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails
	return float64(binary.NativeEndian.Uint64(b[:])>>11+1) / (1 << 53)
}

type sampler struct {
	sources  []*sourceSample
	total    int64
	maxBytes int64
	goos     string
}

// readSample reads the output of `restic ls --json`: the snapshot, then one
// line per node.
func readSample(r io.Reader, maxBytes int64, goos string) (*sampler, error) {
	s := &sampler{maxBytes: maxBytes, goos: goos}
	header := false
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var line struct {
			StructType string   `json:"struct_type"`
			Paths      []string `json:"paths"`
			Path       string   `json:"path"`
			Type       string   `json:"type"`
			Size       int64    `json:"size"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			continue
		}
		switch line.StructType {
		case "snapshot":
			header = true
			for _, p := range line.Paths {
				s.sources = append(s.sources, &sourceSample{path: listedPath(p, goos)})
			}
			// The most specific source first, for a source inside another.
			slices.SortStableFunc(s.sources, func(a, b *sourceSample) int { return cmp.Compare(len(b.path), len(a.path)) })
		case "node":
			s.add(line.Path, line.Type, line.Size)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("restic: error reading ls output: %w", err)
	}
	if !header {
		return nil, errors.New("restic: the snapshot could not be listed")
	}
	return s, nil
}

// listedPath returns source path p the way restic lists it: C:\Users is
// /C/Users in a snapshot.
func listedPath(p, goos string) string {
	if goos == "windows" {
		p = strings.Replace(strings.ReplaceAll(p, `\`, "/"), ":", "", 1)
	}
	return path.Clean("/" + p)
}

func (s *sampler) add(p, nodeType string, size int64) {
	i := slices.IndexFunc(s.sources, func(src *sourceSample) bool {
		return p == src.path || strings.HasPrefix(p, strings.TrimSuffix(src.path, "/")+"/")
	})
	if i < 0 {
		return // a folder above the source paths
	}
	src := s.sources[i]
	src.seen = true
	if nodeType != "file" {
		return
	}
	s.total++
	src.files++
	if !restorableAlone(p, s.goos) {
		return
	}
	f := SampleFile{Path: p, Size: size}
	if src.smallest == nil || (size > 0 && (src.smallest.Size == 0 || size < src.smallest.Size)) {
		src.smallest = &f
	}
	// Restoring an empty file reads no data.
	if size > 0 && size <= s.maxBytes {
		src.uniform.add(f, 1)
		src.bySize.add(f, float64(size))
	}
}

// restorableAlone reports whether p can be selected with --include. restic's
// JSON replaces the bytes of a name that is not UTF-8, so such a file cannot be
// named. On Windows a pattern cannot be escaped (see escapeGlob), and a colon
// marks an alternate data stream.
func restorableAlone(p, goos string) bool {
	if strings.ContainsRune(p, utf8.RuneError) {
		return false
	}
	return goos != "windows" || !strings.ContainsAny(p, "[:")
}

// pick chooses the files to restore: the smallest one of each source path, so
// that every path is covered if at all possible, then random ones of each path
// in turn until the limits are reached.
func (s *sampler) pick() *SnapshotSample {
	out := &SnapshotSample{TotalFiles: s.total}
	maxFiles := max(maxSampleFiles, len(s.sources))
	argBytes := 0
	picked := make(map[string]bool)
	take := func(f SampleFile) bool {
		if picked[f.Path] || len(out.Files) >= maxFiles || f.Size > s.maxBytes-out.Bytes || len(f.Path) > maxSampleArgBytes-argBytes {
			return false
		}
		picked[f.Path] = true
		out.Files = append(out.Files, f)
		out.Bytes += f.Size
		argBytes += len(f.Path)
		return true
	}

	var withFiles []*sourceSample
	for _, src := range s.sources {
		switch {
		case !src.seen:
			out.MissingPaths = append(out.MissingPaths, src.path)
		case src.files == 0:
			out.EmptyPaths = append(out.EmptyPaths, src.path)
		case src.smallest == nil:
			out.UntestedPaths = append(out.UntestedPaths, src.path)
		default:
			withFiles = append(withFiles, src)
		}
	}
	slices.SortStableFunc(withFiles, func(a, b *sourceSample) int { return cmp.Compare(a.smallest.Size, b.smallest.Size) })
	for _, src := range withFiles {
		if !take(*src.smallest) {
			out.UntestedPaths = append(out.UntestedPaths, src.path)
		}
	}
	for i := range maxSampleFiles {
		for _, src := range withFiles {
			for _, d := range []draw{src.bySize, src.uniform} {
				if i < len(d) {
					take(d[i].SampleFile)
				}
			}
		}
	}
	return out
}

// RestoreSample restores files of snapshotID below targetDir. With verify,
// restic reads them back and compares their content with the snapshot.
func (w *Wrapper) RestoreSample(ctx context.Context, dest Destination, snapshotID, targetDir string, files []SampleFile, verify bool) error {
	args := buildRestoreSampleArgs(snapshotID, targetDir, files, verify, runtime.GOOS)
	// "/" tolerates a refused lchown on every file: the scratch folder may sit
	// on a filesystem without Unix owners, and the test is about the data.
	return w.runRestoreJSON(ctx, dest, args, "/")
}

// buildRestoreSampleArgs constructs the arguments of a sample restore. No
// extended attribute is restored: whether the scratch folder's filesystem
// takes them says nothing about the backup.
func buildRestoreSampleArgs(snapshotID, targetDir string, files []SampleFile, verify bool, goos string) []string {
	args := []string{"restore", "--target", targetDir, "--json"}
	if goos != "windows" {
		args = append(args, "--exclude-xattr", "*")
	}
	if verify {
		args = append(args, "--verify")
	}
	for _, f := range files {
		args = append(args, "--include", escapeGlob(f.Path, goos))
	}
	return append(args, "--", snapshotID)
}
