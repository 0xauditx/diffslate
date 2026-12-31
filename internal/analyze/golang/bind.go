// Package golang binds each side of a review in its own source universe.
package golang

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/0xauditx/diffslate/internal/model"
)

type World struct {
	Files    map[string]*File
	Decls    []*Decl
	byObject map[types.Object]*Decl
	packages map[string]*unit
	std      types.Importer
	fs       *token.FileSet
	side     string
}

type File struct {
	diagnostics   []string
	Source        []byte
	Tree          *ast.File
	Valid, Active bool
	Decls         []*Decl
	Imports       []model.ByteRange
	Problems      int
	name          string
	unit          *unit
}

type unit struct {
	files    []*File
	pkg      *types.Package
	info     types.Info
	checking bool
}

func module(src []byte) string {
	for line := range strings.SplitSeq(string(src), "\n") {
		fields := strings.Fields(strings.TrimPrefix(line, "\ufeff"))
		if len(fields) >= 2 && fields[0] == "module" {
			if s, err := strconv.Unquote(fields[1]); err == nil {
				return s
			}
			return fields[1]
		}
	}
	return ""
}

func Bind(s *model.Snapshot) (*World, *World, error) {
	imports := map[string]bool{}
	before := parse(s, "Before", imports)
	after := parse(s, "After", imports)
	exports, err := standard(imports)
	if err != nil {
		return nil, nil, err
	}
	for _, w := range []*World{before, after} {
		w.std = importer.ForCompiler(w.fs, "gc", func(name string) (io.ReadCloser, error) {
			file := exports[name]
			if file == "" {
				return nil, fmt.Errorf("offline import unavailable: %q", name)
			}
			return os.Open(file)
		})
		for _, key := range slices.Sorted(maps.Keys(w.packages)) {
			if _, err := w.Import(key); err != nil {
				return nil, nil, err
			}
		}
		w.collect()
	}
	return before, after, nil
}

// Only ask the local toolchain for packages present in GOROOT. Neither
// module resolution nor the repository's environment participates.
func standard(imports map[string]bool) (map[string]string, error) {
	exports := map[string]string{}
	if len(imports) == 0 {
		return exports, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GOENV=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOWORK=off", "GO111MODULE=off", "GOOS=" + build.Default.GOOS, "GOARCH=" + build.Default.GOARCH}
	root := build.Default.GOROOT
	// Trimmed executables carry no absolute installation paths.
	if root == "" {
		lookup := exec.CommandContext(ctx, "go", "env", "GOROOT")
		lookup.Env = env
		data, err := lookup.Output()
		if err != nil {
			return nil, fmt.Errorf("locate local Go toolchain: %w", err)
		}
		root = strings.TrimSpace(string(data))
		if !filepath.IsAbs(root) {
			return nil, fmt.Errorf("invalid local GOROOT")
		}
	}

	args := []string{"list", "-e", "-export", "-f", "{{.ImportPath}} {{.Export}}", "--"}
	for _, name := range slices.Sorted(maps.Keys(imports)) {
		if name == "unsafe" || name == "C" || name == "std" || name == "all" || name == "cmd" || strings.ContainsAny(name, ".\\: \t\r\n") || !filepath.IsLocal(name) || path.Clean(name) != name {
			continue
		}
		st, err := os.Stat(filepath.Join(root, "src", name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if st.IsDir() {
			args = append(args, name)
		}
	}
	if len(args) == 6 {
		return exports, nil
	}
	cmd := exec.CommandContext(ctx, filepath.Join(root, "bin", "go"), args...)
	cmd.Dir = filepath.Join(root, "src")
	cmd.Env = append(env, "GOROOT="+root)
	if cache := os.Getenv("GOCACHE"); cache != "" {
		cmd.Env = append(cmd.Env, "GOCACHE="+cache)
	}
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("local standard library export: %w", err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		name, file, ok := strings.Cut(line, " ")
		if ok && file != "" {
			exports[name] = file
		}
	}
	return exports, nil
}

func parse(s *model.Snapshot, side string, imports map[string]bool) *World {
	w := &World{side: side, fs: token.NewFileSet(), Files: map[string]*File{}, packages: map[string]*unit{}, byObject: map[types.Object]*Decl{}}
	sources := map[string][]byte{}
	for _, f := range s.Files {
		t := f.Head
		if side == "After" {
			t = f.Worktree
		}
		if t.Kind == model.Regular && !t.Binary && (strings.HasSuffix(f.Path, ".go") || path.Base(f.Path) == "go.mod") {
			sources[f.Path] = t.Content
		}
	}
	ctx := build.Default
	ctx.OpenFile = func(name string) (io.ReadCloser, error) {
		data, ok := sources[filepath.ToSlash(name)]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		dir := path.Dir(name)
		f := &File{name: name, Source: sources[name]}
		w.Files[name] = f
		tree, err := parser.ParseFile(w.fs, name, f.Source, parser.ParseComments|parser.SkipObjectResolution)
		f.Tree, f.Valid = tree, err == nil
		match, err := ctx.MatchFile(dir, path.Base(name))
		if !f.Valid || !match || err != nil {
			continue
		}
		cgo := false
		for _, spec := range tree.Imports {
			pkg, _ := strconv.Unquote(spec.Path.Value)
			if pkg == "C" {
				cgo = true
			}
			imports[pkg] = true
		}
		if cgo && !ctx.CgoEnabled {
			continue
		}
		key := path.Join("<snapshot>", dir)
		for root := dir; ; root = path.Dir(root) {
			if data, ok := sources[path.Join(root, "go.mod")]; ok {
				if mod := module(data); mod != "" {
					rel := dir
					if root != "." {
						rel = strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")
					}
					key = path.Join(mod, rel)
				}
				break
			}
			if root == "." || path.Dir(root) == root {
				break
			}
		}
		if strings.HasSuffix(name, "_test.go") && strings.HasSuffix(tree.Name.Name, "_test") {
			key += "_test"
		}
		u := w.packages[key]
		if u == nil {
			u = &unit{}
			w.packages[key] = u
		}
		if len(u.files) > 0 && u.files[0].Tree.Name.Name != tree.Name.Name {
			continue
		}
		f.unit, f.Active = u, true
		u.files = append(u.files, f)
	}
	return w
}

func (w *World) Import(key string) (*types.Package, error) {
	u := w.packages[key]
	if u == nil {
		return w.std.Import(key)
	}
	if u.checking {
		return nil, fmt.Errorf("import cycle at %q", key)
	}
	if u.pkg != nil {
		return u.pkg, nil
	}
	u.checking = true
	defer func() { u.checking = false }()
	var files []*ast.File
	for _, f := range u.files {
		files = append(files, f.Tree)
	}
	u.info = types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Implicits: map[ast.Node]types.Object{}}
	cfg := types.Config{Importer: w, Sizes: types.SizesFor("gc", build.Default.GOARCH), Error: func(err error) {
		if e, ok := err.(types.Error); ok {
			if f := w.Files[w.fs.PositionFor(e.Pos, false).Filename]; f != nil {
				f.diagnostics = append(f.diagnostics, e.Msg)
				if !e.Soft {
					f.Problems++
				}
			}
		}
	}}
	// Keep the checker's partial results. Only resolved objects can make edges.
	pkg, err := cfg.Check(key, w.fs, files, &u.info)
	if pkg == nil {
		return nil, err
	}
	u.pkg = pkg
	return pkg, nil
}
