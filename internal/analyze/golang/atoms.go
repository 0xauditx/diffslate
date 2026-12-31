package golang

import (
	"fmt"
	"go/parser"
	"go/token"
	"slices"
	"strings"

	"github.com/0xauditx/diffslate/internal/edit"
	"github.com/0xauditx/diffslate/internal/model"
)

func Touches(r model.ByteRange, e model.Edit, side string) bool {
	x := e.OldRange
	if side == "After" {
		x = e.NewRange
	}
	return x.Start < r.End && r.Start < x.End
}

type Part struct {
	Atom            model.Atom
	Decls           []*Decl
	ImportConsumers []*Decl
	Problems        int
}

// Atoms closes declaration constraints across both coordinate spaces.
// Import ownership is a write constraint, never a semantic call edge.
func Atoms(name string, es []model.Edit, before, after *File) ([]Part, error) {
	var groups [][]int
	var decls []*Decl
	indices := map[*Decl][]int{}
	var imports []int
	special := false
	problems := 0
	for i, f := range []*File{before, after} {
		if f == nil {
			continue
		}
		side := []string{"Before", "After"}[i]
		problems += f.Problems
		for _, r := range f.Imports {
			for j, e := range es {
				if Touches(r, e, side) {
					imports = append(imports, j)
				}
			}
		}
		for _, d := range f.Decls {
			for j, e := range es {
				if Touches(d.Ref.Range, e, side) {
					indices[d] = append(indices[d], j)
				}
			}
			if len(indices[d]) > 0 {
				groups = append(groups, indices[d])
				decls = append(decls, d)
				special = special || d.SpecialImport
			}
		}
	}
	var consumers []*Decl
	shared := false
	related := map[int]bool{}
	if len(imports) > 0 {
		groups = append(groups, imports)
		owners := map[string][]int{}
		used := map[*Decl]bool{}
		for _, d := range decls {
			consumes := false
			for _, ref := range d.Refs {
				if ref.Target != nil && ref.Target.Ref.Kind == "import" && len(indices[ref.Target]) > 0 {
					consumes = true
					used[ref.Target] = true
				}
			}
			if consumes {
				consumers = append(consumers, d)
				owners[d.Key] = indices[d]
				for _, idx := range indices[d] {
					related[idx] = true
				}
			}
		}
		for _, d := range decls {
			if d.Ref.Kind == "import" && !used[d] {
				special = true
			}
		}
		if !special && len(owners) == 1 {
			for _, idx := range owners {
				groups = append(groups, []int{imports[0], idx[0]})
			}
		} else {
			shared = true
			if special || len(owners) == 0 {
				// Without trustworthy import uses the entire file is coupled.
				for i := range es {
					related[i] = true
				}
			}
			for _, idx := range imports {
				related[idx] = true
			}
		}
	}
	atoms, err := edit.BuildAtoms(es, groups)
	if err != nil {
		return nil, err
	}
	parts := make([]Part, len(atoms))
	positions := map[model.ByteRange]int{}
	for i, a := range atoms {
		a.Path = name
		parts[i].Atom = a
		for _, e := range a.Edits {
			positions[e.OldRange] = i
		}
	}
	for _, d := range decls {
		i := positions[es[indices[d][0]].OldRange]
		parts[i].Decls = append(parts[i].Decls, d)
	}
	if len(parts) > 0 {
		parts[0].Problems = problems
	}
	if shared {
		if !special && len(consumers) > 1 {
			parts[positions[es[imports[0]].OldRange]].ImportConsumers = consumers
		}
		for idx := range related {
			parts[positions[es[idx].OldRange]].Atom.SharedImport = true
		}
	}
	return parts, nil
}

// ValidatePartial checks one synthetic tree for the entire multi-path action.
// Compare diagnostics against the tree being updated so existing missing
// dependencies cannot license new binding errors.
func ValidatePartial(s *model.Snapshot, a *model.ActionPlan) error {
	partial := false
	for _, item := range a.Files {
		f := item.Before
		if !strings.HasSuffix(f.Path, ".go") || !f.Index.Exists || !f.Worktree.Exists || item.ExpectedAfterHash == f.Index.SHA256 || item.ExpectedAfterHash == f.Worktree.SHA256 {
			continue
		}
		partial = true
		parse := func(src []byte) error {
			_, err := parser.ParseFile(token.NewFileSet(), f.Path, src, parser.SkipObjectResolution)
			return err
		}
		if err := parse(item.TargetBytes); err != nil && (parse(f.Worktree.Content) == nil || parse(f.Index.Content) == nil) {
			return fmt.Errorf("%q: partial selection introduces Go syntax error: %w", f.Path, err)
		}
	}
	if !partial {
		return nil
	}
	projected := &model.Snapshot{Files: slices.Clone(s.Files)}
	for i := range projected.Files {
		f := &projected.Files[i]
		f.Head = f.Worktree
		if a.Op == model.Stage {
			f.Head = f.Index
		}
		f.Worktree = f.Head
	}
	for _, item := range a.Files {
		f := projected.File(item.Path)
		f.Worktree = model.TreeState{Exists: item.TargetExists, Content: item.TargetBytes, Kind: model.Regular}
		if !item.TargetExists {
			f.Worktree = model.TreeState{}
		}
	}
	old, next, err := Bind(projected)
	if err != nil {
		return err
	}
	for _, f := range projected.Files {
		post, pre := next.Files[f.Path], old.Files[f.Path]
		if post == nil || !post.Active {
			continue
		}
		existing := map[string]int{}
		if pre != nil {
			for _, msg := range pre.diagnostics {
				existing[msg]++
			}
		}
		for _, msg := range post.diagnostics {
			if existing[msg] == 0 {
				return fmt.Errorf("%q: partial selection introduces Go binding error: %s", f.Path, msg)
			}
			existing[msg]--
		}
	}
	return nil
}
