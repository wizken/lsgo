package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jc21/lsgo/internal/cli"
)

func runApp(t *testing.T, dir string, args ...string) (stdout, stderr string) {
	t.Helper()

	noEnv := func(string) (string, bool) { return "", false }
	noProbe := func() (int, bool) { return 0, false }

	res, err := cli.ParseArgs(args, noEnv, noProbe)
	if err != nil {
		t.Fatalf("ParseArgs(%v): %v", args, err)
	}
	if res.Options == nil {
		t.Fatalf("ParseArgs(%v) produced no options (help/version requested?)", args)
	}
	var outBuf, errBuf bytes.Buffer
	a := New(res.Options, false, false, "", &outBuf, &errBuf)

	cwd, _ := os.Getwd()
	defer os.Chdir(cwd)
	if dir != "" {
		if err := os.Chdir(dir); err != nil {
			t.Fatal(err)
		}
	}

	a.Run()
	return outBuf.String(), errBuf.String()
}

func writeFile(t *testing.T, path string, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAppListsPlainDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "b.txt"), "")
	writeFile(t, filepath.Join(dir, "a.txt"), "")

	out, _ := runApp(t, dir)
	if out != "a.txt\nb.txt\n" {
		t.Errorf("got %q", out)
	}
}

func TestAppPaginatesAfterFilteringAndSorting(t *testing.T) {
	dir := t.TempDir()
	var names []string
	for i := 1; i <= 35; i++ {
		name := fmt.Sprintf("file%d.txt", i)
		writeFile(t, filepath.Join(dir, name), strings.Repeat("x", 36-i))
		names = append(names, name)
	}
	writeFile(t, filepath.Join(dir, ".hidden"), "")
	writeFile(t, filepath.Join(dir, "aaa.log"), "")

	tests := []struct {
		name       string
		args       []string
		want       []string
		wantStderr string
	}{
		{"default grid", []string{"--width=80", "--across", "-I", "*.log"}, names[:30], `".": matched 35 entries, showing 30`},
		{"last page", []string{"--skip", "33", "--limit=3", "-I", "*.log"}, names[33:], `".": matched 35 entries, showing 2`},
		{"unlimited", []string{"--skip=30", "--limit=0", "-I", "*.log"}, names[30:], ""},
		{"at limit", []string{"--limit=35", "-I", "*.log"}, names, ""},
		{"past end", []string{"--skip=99"}, nil, `".": matched 36 entries, showing 0`},
		{"reverse", []string{"-r", "--skip=1", "--limit=2"}, []string{names[33], names[32]}, `".": matched 36 entries, showing 2`},
		{"sort by size", []string{"--sort=size", "--skip=2", "--limit=2"}, []string{names[33], names[32]}, `".": matched 36 entries, showing 2`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, stderr := runApp(t, dir, tt.args...)
			if got := strings.Fields(out); !slices.Equal(got, tt.want) {
				t.Errorf("stdout = %v, want %v", got, tt.want)
			}
			if strings.TrimSuffix(stderr, "\n") != tt.wantStderr {
				t.Errorf("stderr = %q, want summary %q", stderr, tt.wantStderr)
			}
		})
	}
}

func TestAppPaginatesRecursiveListings(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"1", "2"} {
			writeFile(t, filepath.Join(dir, sub, sub+name+".txt"), "")
		}
	}

	for _, flag := range []string{"-R", "-T"} {
		out, stderr := runApp(t, dir, flag, "--skip=1", "--limit=1")
		wantStderr := "\".\": matched 2 entries, showing 1\n\"b\": matched 2 entries, showing 1\n"
		if !strings.Contains(out, "b2.txt") || strings.Contains(out, "b1.txt") || strings.Contains(out, "a2.txt") || stderr != wantStderr {
			t.Errorf("%s got %q, stderr %q", flag, out, stderr)
		}
	}
}

func TestAppColoursPageSummary(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a"), "")
	writeFile(t, filepath.Join(dir, "b"), "")

	_, stderr := runApp(t, dir, "--limit=1", "--color=always")
	want := "\x1b[33m\".\": matched \x1b[0m\x1b[1;36m2\x1b[0m\x1b[33m entries, showing \x1b[0m\x1b[1;32m1\x1b[0m\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestAppCountsDirectRegularFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "visible.txt"), "")
	writeFile(t, filepath.Join(dir, ".hidden"), "")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "sub", "nested.txt"), "")
	if err := os.Symlink("visible.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if out, stderr := runApp(t, dir, "--count", "-T", "--skip=99"); out != "2\n" || stderr != "" {
		t.Errorf("got count %q, stderr %q, want 2", out, stderr)
	}
	if out, stderr := runApp(t, dir, "--count", ".", "sub"); out != ".: 2\nsub: 1\n" || stderr != "" {
		t.Errorf("got counts %q, stderr %q", out, stderr)
	}
}

func TestAppHidesDotfilesByDefault(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "visible.txt"), "")
	writeFile(t, filepath.Join(dir, ".hidden"), "")

	out, _ := runApp(t, dir)
	if strings.Contains(out, ".hidden") {
		t.Errorf("expected .hidden to be hidden, got %q", out)
	}
	if !strings.Contains(out, "visible.txt") {
		t.Errorf("expected visible.txt to be shown, got %q", out)
	}
}

func TestAppLongViewShowsSize(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "hello.txt"), "hello world")

	out, _ := runApp(t, dir, "-l")
	if !strings.Contains(out, "hello.txt") {
		t.Errorf("expected file name in output, got %q", out)
	}
	if !strings.Contains(out, "11") {
		t.Errorf("expected byte size 11 in output, got %q", out)
	}
}

func TestAppReportsStatErrorForMissingPath(t *testing.T) {
	dir := t.TempDir()
	_, errOut := runApp(t, dir, "does-not-exist")
	if !strings.Contains(errOut, "does-not-exist") {
		t.Errorf("expected error to mention the missing path, got %q", errOut)
	}
}

func TestAppOnlyDirsFilter(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "file.txt"), "")
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, _ := runApp(t, dir, "-D")
	if strings.Contains(out, "file.txt") {
		t.Errorf("expected file.txt to be excluded by --only-dirs, got %q", out)
	}
	if !strings.Contains(out, "subdir") {
		t.Errorf("expected subdir to be shown, got %q", out)
	}
}

func TestAppRecurseFlatPrintsHeaders(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "sub", "nested.txt"), "")
	writeFile(t, filepath.Join(dir, "top.txt"), "")

	out, _ := runApp(t, dir, "-R")
	if !strings.Contains(out, "top.txt") {
		t.Errorf("expected top-level file, got %q", out)
	}
	if !strings.Contains(out, "nested.txt") {
		t.Errorf("expected nested file via recursion, got %q", out)
	}
	if !strings.Contains(out, "sub:") {
		t.Errorf("expected a 'sub:' section header, got %q", out)
	}
}

func TestAppTreeView(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "sub", "nested.txt"), "")

	out, _ := runApp(t, dir, "-T")
	if !strings.Contains(out, "└── nested.txt") && !strings.Contains(out, "├── nested.txt") {
		t.Errorf("expected a tree branch before nested.txt, got %q", out)
	}
}

func TestAppSortReverse(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "")
	writeFile(t, filepath.Join(dir, "b.txt"), "")

	out, _ := runApp(t, dir, "-r")
	if out != "b.txt\na.txt\n" {
		t.Errorf("got %q", out)
	}
}

func TestAppIgnoreGlob(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "keep.txt"), "")
	writeFile(t, filepath.Join(dir, "skip.log"), "")

	out, _ := runApp(t, dir, "-I", "*.log")
	if strings.Contains(out, "skip.log") {
		t.Errorf("expected skip.log to be ignored, got %q", out)
	}
	if !strings.Contains(out, "keep.txt") {
		t.Errorf("expected keep.txt to be shown, got %q", out)
	}
}

func TestAppOnlyFilesFilter(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "file.txt"), "")
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, _ := runApp(t, dir, "--only-files")
	if strings.Contains(out, "subdir") {
		t.Errorf("expected subdir to be excluded by --only-files, got %q", out)
	}
	if !strings.Contains(out, "file.txt") {
		t.Errorf("expected file.txt to be shown, got %q", out)
	}
}

func TestAppAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "hello.txt"), "")

	out, _ := runApp(t, dir, "--absolute")
	abs, err := filepath.Abs(filepath.Join(dir, "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != abs {
		t.Errorf("expected the absolute path %q, got %q", abs, out)
	}
}

func TestAppRealPathResolvesDirectoryLinks(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(dir, "real", "nested")
	links := filepath.Join(dir, "links")
	for _, path := range []string{realDir, links} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []struct{ name, target string }{
		{filepath.Join(dir, "alias"), links},
		{filepath.Join(links, "next"), filepath.Join("..", "real", "nested")},
		{filepath.Join(realDir, "ref"), "item.txt"},
	} {
		if err := os.Symlink(link.target, link.name); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(realDir, "item.txt"), "")
	writeFile(t, filepath.Join(dir, "real", "sibling.txt"), "")

	query := filepath.Join("alias", "next")
	parentQuery := query + string(filepath.Separator) + ".."
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"directory listing", []string{"--absolute", "--realpath", query},
			filepath.Join(realDir, "item.txt") + "\n" + filepath.Join(realDir, "ref") + " -> item.txt\n"},
		{"absolute alone", []string{"--absolute", query},
			filepath.Join(dir, query, "item.txt") + "\n" + filepath.Join(dir, query, "ref") + " -> item.txt\n"},
		{"realpath alone", []string{"--realpath", query}, "item.txt\nref -> item.txt\n"},
		{"directory link as entry", []string{"-d", "--absolute", "--realpath", query},
			filepath.Join(links, "next") + " -> " + filepath.Join("..", "real", "nested") + "\n"},
		{"parent after link", []string{"--absolute", "--realpath", parentQuery},
			realDir + "\n" + filepath.Join(dir, "real", "sibling.txt") + "\n"},
		{"absolute file argument", []string{"--absolute", "--realpath", filepath.Join(dir, query, "ref")},
			filepath.Join(realDir, "ref") + " -> item.txt\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, stderr := runApp(t, dir, tt.args...)
			if stdout != tt.want || stderr != "" {
				t.Errorf("stdout = %q, stderr = %q, want stdout = %q and empty stderr", stdout, stderr, tt.want)
			}
		})
	}
}

func TestAppGroupDirectoriesLast(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "")
	if err := os.Mkdir(filepath.Join(dir, "zdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, _ := runApp(t, dir, "--group-directories-last")
	if out != "a.txt\nzdir\n" {
		t.Errorf("expected the directory listed last, got %q", out)
	}
}

func TestAppListDirsAsFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, _ := runApp(t, filepath.Dir(dir), "-d", filepath.Base(dir))
	if !strings.Contains(out, filepath.Base(dir)) {
		t.Errorf("expected the directory itself to be listed as an entry, got %q", out)
	}
}
