package restic

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// listing builds the output of `restic ls --json`. A node is "dir <path>" or
// "<size> <path>".
func listing(paths []string, nodes ...string) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = fmt.Sprintf("%q", p)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `{"struct_type":"snapshot","paths":[%s]}`+"\n", strings.Join(quoted, ","))
	for _, n := range nodes {
		kind, p, _ := strings.Cut(n, " ")
		if kind == "dir" || kind == "symlink" {
			fmt.Fprintf(&b, `{"struct_type":"node","type":%q,"path":%q}`+"\n", kind, p)
			continue
		}
		fmt.Fprintf(&b, `{"struct_type":"node","type":"file","path":%q,"size":%s}`+"\n", p, kind)
	}
	return b.String()
}

func mustSample(t *testing.T, goos, ls string, maxBytes int64) *SnapshotSample {
	t.Helper()
	s, err := readSample(strings.NewReader(ls), maxBytes, goos)
	if err != nil {
		t.Fatal(err)
	}
	return s.pick()
}

func samplePaths(s *SnapshotSample) []string {
	var out []string
	for _, f := range s.Files {
		out = append(out, f.Path)
	}
	slices.Sort(out)
	return out
}

func TestSample_CoversEverySourcePath(t *testing.T) {
	// /big alone could use up the limit; /etc and /srv/db must still be in.
	ls := listing([]string{"/big", "/etc", "/srv/db"},
		"dir /big", "60 /big/a", "60 /big/b", "60 /big/c",
		"dir /etc", "3 /etc/hosts", "5 /etc/passwd",
		"dir /srv", "dir /srv/db", "20 /srv/db/dump")
	for range 50 {
		s := mustSample(t, "linux", ls, 100)
		if s.Bytes > 100 {
			t.Fatalf("sample of %d bytes, over the limit of 100", s.Bytes)
		}
		for _, prefix := range []string{"/big/", "/etc/", "/srv/db/"} {
			if !slices.ContainsFunc(s.Files, func(f SampleFile) bool { return strings.HasPrefix(f.Path, prefix) }) {
				t.Fatalf("no file of %s in %v", prefix, samplePaths(s))
			}
		}
		if len(s.UntestedPaths)+len(s.MissingPaths)+len(s.EmptyPaths) != 0 {
			t.Fatalf("unexpected problems: %+v", s)
		}
		if s.TotalFiles != 6 {
			t.Fatalf("TotalFiles = %d, want 6", s.TotalFiles)
		}
	}
}

func TestSample_TakesEverythingThatFits(t *testing.T) {
	s := mustSample(t, "linux", listing([]string{"/d"}, "dir /d", "1 /d/a", "2 /d/b", "3 /d/c"), 6)
	if got, want := samplePaths(s), []string{"/d/a", "/d/b", "/d/c"}; !slices.Equal(got, want) {
		t.Errorf("sample = %v, want %v", got, want)
	}
	if s.Bytes != 6 {
		t.Errorf("Bytes = %d, want 6", s.Bytes)
	}
}

func TestSample_ReportsWhatItCannotTest(t *testing.T) {
	s := mustSample(t, "linux", listing([]string{"/dump.sql", "/empty", "/gone", "/link", "/ok"},
		"500 /dump.sql", "dir /empty", "symlink /link", "dir /ok", "1 /ok/f"), 100)
	if !slices.Equal(s.UntestedPaths, []string{"/dump.sql"}) {
		t.Errorf("UntestedPaths = %v", s.UntestedPaths)
	}
	if !slices.Equal(s.MissingPaths, []string{"/gone"}) {
		t.Errorf("MissingPaths = %v", s.MissingPaths)
	}
	slices.Sort(s.EmptyPaths)
	if !slices.Equal(s.EmptyPaths, []string{"/empty", "/link"}) {
		t.Errorf("EmptyPaths = %v", s.EmptyPaths)
	}
	if got := samplePaths(s); !slices.Equal(got, []string{"/ok/f"}) {
		t.Errorf("sample = %v", got)
	}
}

func TestSample_PrefersFilesWithContent(t *testing.T) {
	s := mustSample(t, "linux", listing([]string{"/d", "/only-empty"},
		"dir /d", "0 /d/lock", "9 /d/data", "0 /only-empty/x"), 100)
	if got, want := samplePaths(s), []string{"/d/data", "/only-empty/x"}; !slices.Equal(got, want) {
		t.Errorf("sample = %v, want %v", got, want)
	}
}

func TestSample_SourceInsideAnother(t *testing.T) {
	s := mustSample(t, "linux", listing([]string{"/data", "/data/db"},
		"dir /data", "1 /data/a", "dir /data/db", "500 /data/db/f", "1 /data/dbx"), 100)
	if !slices.Equal(s.UntestedPaths, []string{"/data/db"}) {
		t.Errorf("UntestedPaths = %v, want the inner source only", s.UntestedPaths)
	}
}

func TestSample_RootSource(t *testing.T) {
	s := mustSample(t, "linux", listing([]string{"/"}, "dir /etc", "1 /etc/hosts"), 100)
	if got := samplePaths(s); !slices.Equal(got, []string{"/etc/hosts"}) {
		t.Errorf("sample = %v", got)
	}
}

func TestSample_Limits(t *testing.T) {
	var many, long []string
	for i := range 1000 {
		many = append(many, fmt.Sprintf("1 /d/%04d", i))
		long = append(long, fmt.Sprintf("1 /d/%04d%s", i, strings.Repeat("x", 1000)))
	}
	s := mustSample(t, "linux", listing([]string{"/d"}, many...), 1<<30)
	if len(s.Files) != maxSampleFiles {
		t.Errorf("%d files, want %d", len(s.Files), maxSampleFiles)
	}
	seen := map[string]bool{}
	for _, f := range s.Files {
		if seen[f.Path] {
			t.Errorf("%s picked twice", f.Path)
		}
		seen[f.Path] = true
	}
	other := mustSample(t, "linux", listing([]string{"/d"}, many...), 1<<30)
	if slices.Equal(samplePaths(s), samplePaths(other)) {
		t.Error("two samples of 100 out of 1000 files are the same: not random")
	}

	s = mustSample(t, "linux", listing([]string{"/d"}, long...), 1<<30)
	n := 0
	for _, f := range s.Files {
		n += len(f.Path)
	}
	if n > maxSampleArgBytes || len(s.Files) == 0 {
		t.Errorf("%d files with %d bytes of paths, limit %d", len(s.Files), n, maxSampleArgBytes)
	}
}

// TestSample_ReachesTheData: ten files hold nearly all the data among ten
// thousand small ones. Drawing every file alike would pick one of them in one
// test out of ten.
func TestSample_ReachesTheData(t *testing.T) {
	var nodes []string
	for i := range 10_000 {
		nodes = append(nodes, fmt.Sprintf("10 /d/small%d", i))
	}
	for i := range 10 {
		nodes = append(nodes, fmt.Sprintf("50000000 /d/large%d", i))
	}
	for range 20 {
		s := mustSample(t, "linux", listing([]string{"/d"}, nodes...), 1<<30)
		large := 0
		for _, f := range s.Files {
			if f.Size > 10 {
				large++
			}
		}
		if large < 9 || len(s.Files)-large < maxSampleFiles/3 {
			t.Fatalf("%d large files among %d, want nearly all of them and many small ones", large, len(s.Files))
		}
	}
}

// TestSample_CoversManySources: a policy may have more source paths than a
// sample has files.
func TestSample_CoversManySources(t *testing.T) {
	var paths, nodes []string
	for i := range 2 * maxSampleFiles {
		paths = append(paths, fmt.Sprintf("/s%d", i))
		nodes = append(nodes, fmt.Sprintf("1 /s%d/f", i))
	}
	s := mustSample(t, "linux", listing(paths, nodes...), 1<<30)
	if len(s.UntestedPaths) != 0 || len(s.Files) != len(paths) {
		t.Errorf("%d files for %d source paths, untested: %v", len(s.Files), len(paths), s.UntestedPaths)
	}
}

// TestSample_LeavesOutNamesItCannotSelect: such a file must not make a test
// fail, and must not hide that nothing else of its path was tested.
func TestSample_LeavesOutNamesItCannotSelect(t *testing.T) {
	ls := listing([]string{"/a", "/b"}, "1 /a/ok", "1 /a/bad\uFFFD", "1 /b/bad\uFFFD")
	s := mustSample(t, "linux", ls, 100)
	if got := samplePaths(s); !slices.Equal(got, []string{"/a/ok"}) {
		t.Errorf("sample = %v", got)
	}
	if !slices.Equal(s.UntestedPaths, []string{"/b"}) {
		t.Errorf("UntestedPaths = %v", s.UntestedPaths)
	}
}

func TestSample_WindowsPaths(t *testing.T) {
	s := mustSample(t, "windows", listing([]string{`C:\Users\me`, `\\nas\share\docs`},
		"dir /C", "dir /C/Users/me", "1 /C/Users/me/f", "1 /C/Users/me/a[1]", "1 /C/Users/me/f:stream", "2 /nas/share/docs/g"), 100)
	if got, want := samplePaths(s), []string{"/C/Users/me/f", "/nas/share/docs/g"}; !slices.Equal(got, want) {
		t.Errorf("sample = %v, want %v", got, want)
	}
	if len(s.MissingPaths) != 0 {
		t.Errorf("MissingPaths = %v", s.MissingPaths)
	}
}

func TestReadSample_NoSnapshot(t *testing.T) {
	if _, err := readSample(strings.NewReader(""), 1, "linux"); err == nil {
		t.Error("an empty listing must be an error, not a snapshot without files")
	}
}

func TestBuildRestoreSampleArgs(t *testing.T) {
	files := []SampleFile{{Path: "/d/a[1]"}, {Path: "/d/-b"}}
	got := buildRestoreSampleArgs("abc", "/scratch", files, true, "linux")
	want := []string{"restore", "--target", "/scratch", "--json", "--exclude-xattr", "*", "--verify",
		"--include", `/d/a\[1]`, "--include", "/d/-b", "--", "abc"}
	if !slices.Equal(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}
	if got := buildRestoreSampleArgs("abc", "/scratch", files, false, "linux"); slices.Contains(got, "--verify") {
		t.Errorf("args = %q, must not verify", got)
	}
}
