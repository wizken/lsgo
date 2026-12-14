package fsx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Dir provides a cached list of the entry names inside a directory that's
// being listed. It's shared with each of its children so that per-file
// checks -- like "is there a matching .c file for this .o file?" -- can see
// their siblings.
type Dir struct {
	// Path is the path that was read.
	Path string

	// names holds every entry's name in byte order, before any filtering.
	names []string
}

// ReadDir reads the entries of the directory at path.
func ReadDir(path string) (*Dir, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()

	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return &Dir{Path: path, names: names}, nil
}

// Contains reports whether this directory contains an entry with the given
// path, used to detect e.g. a matching source file for a compiled object.
func (d *Dir) Contains(path string) bool {
	name := filepath.Base(path)
	_, found := slices.BinarySearch(d.names, name)
	return found && d.Join(name) == path
}

// Join appends a child path onto this directory's path.
func (d *Dir) Join(child string) string {
	return filepath.Join(d.Path, child)
}

// DotFilter controls which of a directory's dot-prefixed entries --
// ordinary dotfiles, and the special "." and ".." entries -- are included
// in a listing.
type DotFilter int

const (
	// JustFiles hides anything starting with a dot. This is the default.
	JustFiles DotFilter = iota

	// Dotfiles shows dotfiles, but not "." or "..".
	Dotfiles

	// DotfilesAndDots shows dotfiles, plus "." and "..".
	DotfilesAndDots
)

// DotFilterFromCount turns a count of how many times -a/--all was given
// into a DotFilter: -a shows dotfiles, -aa also shows "." and "..".
func DotFilterFromCount(count int) DotFilter {
	switch {
	case count <= 0:
		return JustFiles
	case count == 1:
		return Dotfiles
	default:
		return DotfilesAndDots
	}
}

func (df DotFilter) showsDotfiles() bool { return df != JustFiles }
func (df DotFilter) showsDots() bool     { return df == DotfilesAndDots }

// Page selects a range from a filtered, sorted directory listing.
// A limit of zero shows all entries after Skip.
type Page struct {
	Skip  int
	Limit int
}

func (p Page) bounds(total int) (start, end int) {
	start, end = min(p.Skip, total), total
	if p.Limit > 0 {
		end = start + min(p.Limit, total-start)
	}
	return start, end
}

// ListFiles returns the page to render and the matching entry count before
// pagination. Name-only ordering can select the page before reading metadata.
func (d *Dir) ListFiles(filter FileFilter, git *GitCache, page Page) ([]*File, int, []error) {
	gitIgnoring := filter.GitIgnore == GitIgnoreCheckAndIgnore
	if !filter.OnlyDirs && !filter.OnlyFiles && !filter.NoSymlinks && filter.DirGrouping == DirGroupNone &&
		(filter.Sort.Field == SortByName || filter.Sort.Field == SortByNameMixHidden || filter.Sort.Field == SortUnsorted) {
		names := d.visibleNames(filter.DotFilter, git, gitIgnoring)
		names = slices.DeleteFunc(names, filter.IgnorePatterns.IsIgnored)
		if filter.Sort.Field != SortUnsorted {
			slices.SortStableFunc(names, filter.Sort.compareNames)
		}
		if filter.Reverse {
			slices.Reverse(names)
		}
		start, end := page.bounds(len(names))
		files, errs := d.loadFiles(names[start:end])
		return files, len(names), errs
	}

	files, errs := d.Files(filter.DotFilter, git, gitIgnoring)
	files = filter.FilterChildFiles(files)
	filter.SortFiles(files)
	start, end := page.bounds(len(files))
	return files[start:end], len(files), errs
}

// Files reads this directory's children as File values, applying the given
// dot filter and optionally consulting a GitCache to skip git-ignored
// entries. Entries that fail to stat are reported as errors alongside the
// path that caused them, rather than aborting the whole listing.
func (d *Dir) Files(dots DotFilter, git *GitCache, gitIgnoring bool) ([]*File, []error) {
	return d.loadFiles(d.visibleNames(dots, git, gitIgnoring))
}

func (d *Dir) visibleNames(dots DotFilter, git *GitCache, gitIgnoring bool) []string {
	names := make([]string, 0, len(d.names))
	if dots.showsDots() {
		names = append(names, ".", "..")
	}

	for _, name := range d.names {
		if !dots.showsDotfiles() && strings.HasPrefix(name, ".") {
			continue
		}
		if gitIgnoring && git != nil {
			status := git.Status(d.Join(name), false)
			if status.Unstaged == GitIgnored {
				continue
			}
		}
		names = append(names, name)
	}
	return names
}

func (d *Dir) loadFiles(names []string) ([]*File, []error) {
	files := make([]*File, 0, len(names))
	var errs []error
	for _, name := range names {
		var f *File
		var err error
		switch name {
		case ".":
			f, err = newDotEntry(d.Path, name, d)
		case "..":
			f, err = newDotEntry(d.Join(name), name, d)
		default:
			f, err = NewFile(d.Join(name), d, name)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		files = append(files, f)
	}

	return files, errs
}

// CountFiles counts a directory's direct regular files, including hidden files.
func CountFiles(path string) (uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("%s: not a directory", path)
	}

	dir, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer dir.Close()

	var count uint64
	for {
		entries, err := dir.ReadDir(512)
		for _, entry := range entries {
			if entry.Type().IsRegular() {
				count++
			}
		}
		switch err {
		case nil:
		case io.EOF:
			return count, nil
		default:
			return 0, err
		}
	}
}

// DirTotalSize sums the size of every regular file reachable under path
// (--total-size). Entries that can't be read (permission errors, races
// with concurrent deletion, etc.) are silently skipped rather than
// aborting the walk, matching the project's usual best-effort error
// style for filesystem scans.
func DirTotalSize(path string) (uint64, bool) {
	var total uint64

	err := filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best-effort: skip unreadable entries
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += uint64(max(info.Size(), 0))
			}
		}
		return nil
	})
	if err != nil {
		return 0, false
	}
	return total, true
}
