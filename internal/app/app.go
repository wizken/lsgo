// Package app wires together the cli, fsx, theme, and output packages into
// lsgo's actual run loop: work out what was named on the command line,
// print any plain files first, then print each directory (recursively, if
// asked) in whichever view was selected.
package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jc21/lsgo/internal/cli"
	"github.com/jc21/lsgo/internal/fsx"
	"github.com/jc21/lsgo/internal/output"
	"github.com/jc21/lsgo/internal/style"
	"github.com/jc21/lsgo/internal/theme"
)

// Exit codes, matching the reference implementation's conventions.
const (
	ExitSuccess    = 0
	ExitRuntimeErr = 1
	ExitOptionsErr = 3
)

// App holds everything a run needs: the resolved options, the rendering
// theme, an optional Git status cache, and where to write output.
type App struct {
	Opts   *cli.Options
	Theme  theme.Theme
	Git    *fsx.GitCache
	Stdout io.Writer
	Stderr io.Writer

	stderrColours bool
}

// New builds an App from resolved options. Terminal detection applies to
// each output stream for --color=auto. lsColors is the raw LS_COLORS value.
func New(opts *cli.Options, stdoutIsTerminal, stderrIsTerminal bool, lsColors string, stdout, stderr io.Writer) *App {
	th := theme.Build(opts.ColorMode, opts.ColorScale, stdoutIsTerminal, lsColors)

	var git *fsx.GitCache
	if shouldScanForGit(opts) {
		git = fsx.NewGitCache()
		git.Prime(opts.Paths)
	}

	return &App{
		Opts: opts, Theme: th, Git: git, Stdout: stdout, Stderr: stderr,
		stderrColours: opts.ColorMode.Enabled(stderrIsTerminal),
	}
}

func shouldScanForGit(opts *cli.Options) bool {
	if opts.Count {
		return false
	}
	if opts.Filter.GitIgnore == fsx.GitIgnoreCheckAndIgnore {
		return true
	}
	if opts.TableOptions == nil {
		return false
	}
	cols := opts.TableOptions.Columns
	return cols.Git || cols.GitRepos || cols.GitReposNoStatus
}

// Run lists everything named in Opts.Paths (defaulting to the current
// directory) and returns the process exit code.
func (a *App) Run() int {
	paths := a.Opts.Paths
	if len(paths) == 0 {
		paths = []string{"."}
	}
	if a.Opts.Count {
		return a.printCounts(paths)
	}

	var files []*fsx.File
	var dirs []*fsx.Dir
	exitStatus := ExitSuccess

	for _, p := range paths {
		f, err := fsx.NewFile(p, nil, "")
		if err != nil {
			exitStatus = ExitRuntimeErr
			fmt.Fprintf(a.Stderr, "%s: %s\n", p, unwrapStatErr(err))
			continue
		}

		if a.Opts.RealPath {
			f.Path = resolveEntryPath(f.Path)
		}

		if path, ok := a.directoryToList(f); ok {
			d, err := fsx.ReadDir(path)
			if err != nil {
				exitStatus = ExitRuntimeErr
				fmt.Fprintf(a.Stderr, "%s: %s\n", p, err)
				continue
			}
			dirs = append(dirs, d)
		} else {
			files = append(files, f)
		}
	}

	noFiles := len(files) == 0
	isOnlyDir := len(dirs) == 1 && noFiles

	files = a.Opts.Filter.FilterArgumentFiles(files)
	a.Opts.Filter.SortFiles(files)
	a.printFiles(files)

	a.printDirs(dirs, true, isOnlyDir, 1)

	return exitStatus
}

// resolveEntryPath resolves the parent directories while preserving the entry name.
func resolveEntryPath(path string) string {
	parent, name := filepath.Split(path)
	if name == "." || name == ".." {
		parent, name = path, ""
	}

	// Resolve before making the path absolute so a symlink followed by ".."
	// is walked in filesystem order.
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return path
	}
	if !filepath.IsAbs(resolved) {
		cwd, err := os.Getwd()
		if err != nil {
			return path
		}
		cwd, err = filepath.EvalSymlinks(cwd)
		if err != nil {
			return path
		}
		resolved = filepath.Join(cwd, resolved)
	}
	return filepath.Join(resolved, name)
}

func (a *App) directoryToList(f *fsx.File) (string, bool) {
	if a.Opts.DirAction.Kind == cli.DirAsFile {
		return "", false
	}
	if a.Opts.RealPath && f.IsLink() {
		// When listing a directory's contents, the directory link is an
		// ancestor of every displayed entry.
		path, err := filepath.EvalSymlinks(f.Path)
		if err != nil {
			return "", false
		}
		info, err := os.Stat(path)
		return path, err == nil && info.IsDir()
	}
	return f.Path, f.PointsToDirectory()
}

func (a *App) printCounts(paths []string) int {
	exitStatus := ExitSuccess
	for _, path := range paths {
		count, err := fsx.CountFiles(path)
		if err != nil {
			fmt.Fprintln(a.Stderr, err)
			exitStatus = ExitRuntimeErr
			continue
		}
		if len(paths) == 1 {
			fmt.Fprintln(a.Stdout, count)
		} else {
			fmt.Fprintf(a.Stdout, "%s: %d\n", path, count)
		}
	}
	return exitStatus
}

func unwrapStatErr(err error) error {
	if se, ok := err.(*fsx.StatError); ok {
		return se.Err
	}
	return err
}

func (a *App) printPageSummary(path string, matched, shown int) {
	if limit := a.Opts.Page.Limit; limit <= 0 || matched <= limit {
		return
	}

	var label, total, displayed style.Style
	if a.stderrColours {
		label = style.Yellow.Normal()
		total = style.Cyan.Bold()
		displayed = style.Green.Bold()
	}

	fmt.Fprintf(a.Stderr, "%s%s%s%s\n",
		label.Paint(fmt.Sprintf("%q: matched ", path)), total.Paint(strconv.Itoa(matched)),
		label.Paint(" entries, showing "), displayed.Paint(strconv.Itoa(shown)))
}

// printDirs prints each directory's header (unless it's the sole thing
// being listed) and contents, recursing into subdirectories itself when
// --recurse was given without --tree (tree recursion is instead handled
// inline by the details renderer, since it needs to interleave rows).
func (a *App) printDirs(dirs []*fsx.Dir, first, isOnlyDir bool, depth int) {
	for i, dir := range dirs {
		children, matched, errs := dir.ListFiles(a.Opts.Filter, a.Git, a.Opts.Page)
		a.printPageSummary(dir.Path, matched, len(children))
		for _, e := range errs {
			fmt.Fprintf(a.Stderr, "[%s]\n", e)
		}

		// no leading blank line before the very first thing printed
		if !first || i != 0 {
			_, _ = fmt.Fprintln(a.Stdout)
		}

		if !isOnlyDir {
			fmt.Fprintf(a.Stdout, "%s:\n", dir.Path)
		}

		a.printFiles(children)

		if a.Opts.DirAction.Kind == cli.DirRecurse && !a.Opts.DirAction.Recurse.Tree &&
			!a.Opts.DirAction.Recurse.IsTooDeep(depth) {
			var childDirs []*fsx.Dir
			for _, c := range children {
				if c.IsDirectory() && !c.IsDotEntry {
					if cd, err := fsx.ReadDir(c.Path); err == nil {
						childDirs = append(childDirs, cd)
					} else {
						fmt.Fprintf(a.Stderr, "%s: %s\n", c.Path, err)
					}
				}
			}

			a.printDirs(childDirs, false, false, depth+1)
		}
	}
}

// printFiles renders one set of files (either the loose files named
// directly on the command line, or one directory's children) using
// whichever view was selected.
func (a *App) printFiles(files []*fsx.File) {
	if len(files) == 0 {
		return
	}

	switch a.Opts.Mode {
	case cli.ModeGrid:
		if a.Opts.HasWidth {
			cells := make([]output.Cell, len(files))
			for i, f := range files {
				cells[i] = output.RenderFileName(&a.Theme, a.Opts.FileNameOptions, f, false)
			}
			fmt.Fprint(a.Stdout, output.RenderGrid(cells, a.Opts.TerminalWidth, a.Opts.GridAcross))
			return
		}
		fallthrough

	case cli.ModeLines:
		fmt.Fprint(a.Stdout, output.RenderOneLine(&a.Theme, a.Opts.FileNameOptions, files))

	case cli.ModeDetails:
		var recurse *output.RecurseOptions
		if a.Opts.DirAction.Kind == cli.DirRecurse {
			r := a.Opts.DirAction.Recurse
			recurse = &r
		}

		renderer := &output.DetailsRenderer{
			Theme:           &a.Theme,
			FileNameOptions: a.Opts.FileNameOptions,
			Options: output.DetailsOptions{
				Table:      a.Opts.TableOptions,
				Header:     a.Opts.Header,
				ShowXattrs: a.Opts.ShowXattrs,
			},
			Recurse:    recurse,
			Filter:     a.Opts.Filter,
			Page:       a.Opts.Page,
			Git:        a.Git,
			ReportPage: a.printPageSummary,
		}

		if err := renderer.Render(a.Stdout, files); err != nil {
			_, _ = fmt.Fprintln(a.Stderr, err)
		}
	}
}
