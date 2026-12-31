package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/0xauditx/diffslate/internal/model"
)

type Decl struct {
	Ref                           model.SymbolRef
	Key, Signature, Body, Value   string
	Test, Exported, SpecialImport bool
	Refs                          []Reference
	Unresolved                    int
	node                          ast.Node
}

type Reference struct {
	Target                *Decl
	Site                  model.SymbolRef
	Key, Text             string
	Call, Skip, Assertion bool
}

func (w *World) span(n ast.Node) model.ByteRange {
	return model.ByteRange{Start: w.fs.PositionFor(n.Pos(), false).Offset, End: w.fs.PositionFor(n.End(), false).Offset}
}

func (w *World) symbol(f *File, n ast.Node, name, kind string) model.SymbolRef {
	pos := w.fs.PositionFor(n.Pos(), false)
	return model.SymbolRef{Path: f.name, Side: w.side, Name: name, Kind: kind, Line: pos.Line, Column: pos.Column, Range: w.span(n)}
}

func normalize(src []byte) string {
	ts, _ := tokens(src)
	// Comments remain significant to formatting, but are not a change
	// to a signature or the identity of a call.
	ts = slices.DeleteFunc(ts, func(t string) bool { return strings.HasPrefix(t, "COMMENT\x00") })
	return strings.Join(ts, "\x00")
}

func (w *World) collect() {
	for _, name := range slices.Sorted(maps.Keys(w.Files)) {
		f := w.Files[name]
		if !f.Active {
			continue
		}
		for _, node := range f.Tree.Decls {
			switch n := node.(type) {
			case *ast.FuncDecl:
				w.declare(f, n, n.Name, "func")
			case *ast.GenDecl:
				if n.Tok == token.IMPORT {
					f.Imports = append(f.Imports, w.span(n))
				}
				for _, spec := range n.Specs {
					switch x := spec.(type) {
					case *ast.ImportSpec:
						w.declare(f, x, x.Name, "import")
					case *ast.TypeSpec:
						w.declare(f, x, x.Name, "type")
					case *ast.ValueSpec:
						for _, id := range x.Names {
							w.declare(f, x, id, n.Tok.String())
						}
					}
				}
			}
		}
	}
	for _, d := range w.Decls {
		w.references(w.Files[d.Ref.Path], d)
	}
}

func (w *World) declare(f *File, n ast.Node, id *ast.Ident, kind string) {
	info := &f.unit.info
	obj := info.Defs[id]
	name := ""
	if id != nil {
		name = id.Name
	}
	d := &Decl{node: n, Exported: ast.IsExported(name)}
	r := w.span(n)
	end := r.End
	switch x := n.(type) {
	case *ast.FuncDecl:
		if x.Body != nil {
			end = w.span(x.Body).Start
			d.Body = normalize(f.Source[end:r.End])
		}
		if x.Recv != nil && len(x.Recv.List) > 0 {
			recv := w.span(x.Recv.List[0].Type)
			name = "(" + string(f.Source[recv.Start:recv.End]) + ")." + name
		} else if strings.HasSuffix(f.name, "_test.go") {
			d.Test = strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Benchmark") || strings.HasPrefix(name, "Fuzz")
		}
	case *ast.ImportSpec:
		if id == nil {
			obj = info.Implicits[x]
		}
		pkg, _ := strconv.Unquote(x.Path.Value)
		d.SpecialImport = pkg == "C" || name == "." || name == "_"
		name = pkg
	case *ast.TypeSpec:
		if obj != nil {
			if st, ok := obj.Type().Underlying().(*types.Struct); ok && x.Assign == token.NoPos {
				if _, direct := x.Type.(*ast.StructType); direct {
					for i := range st.NumFields() {
						w.byObject[st.Field(i)] = d
					}
				}
			}
		}
	case *ast.ValueSpec:
		if c, ok := obj.(*types.Const); ok {
			d.Value = c.Val().ExactString()
		}
	}
	d.Ref = w.symbol(f, n, name, kind)
	d.Key = f.unit.pkg.Path() + "." + name
	d.Signature = strings.TrimSpace(string(f.Source[r.Start:end]))
	if obj != nil {
		w.byObject[obj] = d
		if fn, ok := obj.(*types.Func); ok {
			d.Key = identity(fn)
		}
	}
	f.Decls = append(f.Decls, d)
	w.Decls = append(w.Decls, d)
}

// A receiver's named type is stable across pointer/value method sets.
func identity(fn *types.Func) string {
	if recv := fn.Signature().Recv(); recv != nil {
		t := recv.Type()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil {
			return n.Obj().Pkg().Path() + "." + n.Obj().Name() + "." + fn.Name()
		}
	}
	return fn.FullName()
}

func assertionPackage(pkg string) bool {
	return path.Base(pkg) == "assert" || path.Base(pkg) == "require"
}

// called returns only syntactically direct callees, including instantiated
// generic functions. Function-valued variables are not direct bindings.
func called(e ast.Expr) *ast.Ident {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	case *ast.IndexExpr:
		return called(x.X)
	case *ast.IndexListExpr:
		return called(x.X)
	}
	return nil
}

func testingReceiver(t types.Type) bool {
	if t == nil {
		return false
	}
	p, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	n, ok := types.Unalias(p.Elem()).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "testing" && slices.Contains([]string{"T", "B", "F"}, n.Obj().Name())
}

func (w *World) references(f *File, d *Decl) {
	info := &f.unit.info
	calls := map[*ast.Ident]*ast.CallExpr{}
	ast.Inspect(d.node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if info.Types[x.Fun].IsType() {
				break
			}
			id := called(x.Fun)
			switch info.Uses[id].(type) {
			case *types.Func:
				calls[id] = x
			case *types.Builtin:
			default:
				d.Unresolved++
				// A missing assertion library cannot supply an edge. The receiver
				// can still be bound to an explicit package import, including aliases.
				if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok {
						if pkg, ok := info.Uses[id].(*types.PkgName); ok && assertionPackage(pkg.Imported().Path()) {
							d.Refs = append(d.Refs, Reference{Site: w.symbol(f, x, sel.Sel.Name, "unresolved assertion"), Assertion: true})
						}
					}
				}
			}
		case *ast.Ident:
			obj := info.Uses[x]
			if obj == nil {
				break
			}
			var site ast.Node = x
			ref := Reference{}
			switch o := obj.(type) {
			case *types.Func:
				fn := o.Origin()
				obj = fn
				sig := fn.Signature()
				if sig.Recv() != nil && types.IsInterface(sig.Recv().Type()) {
					d.Unresolved++
					return true
				}
				ref.Key = identity(fn)
				if call := calls[x]; call != nil {
					site = call
					ref.Call = true
					if fn.Pkg() != nil {
						pkg := fn.Pkg().Path()
						if pkg == "reflect" && (fn.Name() == "Call" || fn.Name() == "CallSlice") {
							d.Unresolved++
							return true
						}
						if pkg == "testing" {
							if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && testingReceiver(info.TypeOf(sel.X)) {
								ref.Skip = slices.Contains([]string{"Skip", "Skipf", "SkipNow"}, fn.Name())
								ref.Assertion = slices.Contains([]string{"Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow"}, fn.Name())
							}
						}
						if assertionPackage(pkg) {
							ref.Assertion = true
						}
					}
				}
			case *types.Var:
				obj = o.Origin()
			}
			ref.Target = w.byObject[obj]
			if ref.Target == nil && !ref.Call {
				break
			}
			ref.Site = w.symbol(f, site, x.Name, "use")
			if ref.Call {
				ref.Site.Kind = "call"
				r := ref.Site.Range
				ref.Text = normalize(f.Source[r.Start:r.End])
			}
			d.Refs = append(d.Refs, ref)
		}
		return true
	})
}

// Pairs matches declarations by package and receiver identity, never by
// method name alone. Duplicate identities are deliberately left unmatched.
func Pairs(a, b *World) map[*Decl]*Decl {
	index := func(w *World) map[string]*Decl {
		m := map[string]*Decl{}
		for _, d := range w.Decls {
			if d.Ref.Kind == "import" {
				continue
			}
			if _, ok := m[d.Key]; ok {
				m[d.Key] = nil
			} else {
				m[d.Key] = d
			}
		}
		return m
	}
	x, y := index(a), index(b)
	pairs := map[*Decl]*Decl{}
	for k, d := range x {
		if e := y[k]; e != nil && d != nil {
			pairs[d] = e
			pairs[e] = d
		}
	}
	return pairs
}

func Changed(d, other *Decl) bool {
	return other == nil || normalize([]byte(d.Signature)) != normalize([]byte(other.Signature)) || d.Value != other.Value
}
