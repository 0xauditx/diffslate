// Package cluster groups edits only through references resolved in the same
// source snapshot. File membership and name similarity never create edges.
package cluster

import (
	"slices"
	"strings"

	"github.com/0xauditx/diffslate/internal/analyze/fallback"
	goanalysis "github.com/0xauditx/diffslate/internal/analyze/golang"
	"github.com/0xauditx/diffslate/internal/model"
)

type forest []int

func (p forest) root(i int) int {
	for p[i] != i {
		p[i] = p[p[i]]
		i = p[i]
	}
	return i
}
func (p forest) join(i, j int) {
	i, j = p.root(i), p.root(j)
	p[max(i, j)] = min(i, j)
}

func Build(s *model.Snapshot, edits map[string][]model.Edit, before, after *goanalysis.World, focus string, report *model.Report) error {
	var parts []goanalysis.Part
	files := slices.Clone(s.Files)
	slices.SortFunc(files, func(a, b model.FileState) int { return strings.Compare(a.Path, b.Path) })
	for _, f := range files {
		es := edits[f.Path]
		if len(es) == 0 {
			continue
		}
		old, next := before.Files[f.Path], after.Files[f.Path]
		if f.Binary || old == nil && next == nil || old != nil && !old.Active || next != nil && !next.Active {
			c := fallback.File(f.Path, es)
			if old != nil || next != nil {
				c.UnresolvedCount++
			}
			report.Clusters = append(report.Clusters, c)
			report.Summary.Unsupported++
			continue
		}
		if !f.ModeChanged && !f.Renamed && !f.Copied && !f.Conflicted && goanalysis.FormattingOnly(old, next) {
			c := model.Cluster{Kind: "Standalone", AnalysisTier: "Go", FormattingOnly: true, Atoms: []model.Atom{{Path: f.Path, Edits: es}}}
			report.FoldedFormatting = append(report.FoldedFormatting, c)
			continue
		}
		group, err := goanalysis.Atoms(f.Path, es, old, next)
		if err != nil {
			return err
		}
		parts = append(parts, group...)
	}
	report.Clusters = append(report.Clusters, connect(parts, goanalysis.Pairs(before, after))...)
	// Only distinct, independently selectable groups can cut an import.
	first := map[string]int{}
	for i, c := range report.Clusters {
		for _, a := range c.Atoms {
			if !a.SharedImport {
				continue
			}
			if j, ok := first[a.Path]; ok && j != i {
				if j >= 0 {
					report.SharedImports = append(report.SharedImports, a.Path)
				}
				first[a.Path] = -1
			} else {
				first[a.Path] = i
			}
		}
	}
	slices.Sort(report.SharedImports)
	for _, list := range [][]model.Cluster{report.Clusters, report.FoldedFormatting} {
		for i := range list {
			c := &list[i]
			for j, a := range c.Atoms {
				if a.SharedImport && first[a.Path] >= 0 {
					c.Atoms[j].SharedImport = false
				}
			}
			if focus != "" {
				c.Focus = "Outside Focus"
				for _, a := range c.Atoms {
					if a.Path == focus || strings.HasPrefix(a.Path, strings.TrimSuffix(focus, "/")+"/") {
						c.Focus = "Focused"
					}
				}
				for _, sym := range c.Symbols {
					if sym.Name == focus || strings.HasSuffix(sym.Name, "."+focus) {
						c.Focus = "Focused"
					}
				}
			}
		}
	}
	return nil
}

func connect(parts []goanalysis.Part, pairs map[*goanalysis.Decl]*goanalysis.Decl) []model.Cluster {
	parent := make(forest, len(parts))
	owner := map[*goanalysis.Decl]int{}
	for i, p := range parts {
		parent[i] = i
		for _, d := range p.Decls {
			owner[d] = i
		}
	}
	edges := make([][]model.Evidence, len(parts))
	for i, p := range parts {
		for _, d := range p.Decls {
			// A line edit can contain an unchanged call. Cancel identical calls
			// before testing ranges so body-only utility edits cannot act as hubs.
			unchanged := map[string]int{}
			if other := pairs[d]; other != nil {
				for _, r := range other.Refs {
					if r.Call {
						unchanged[r.Key+"\n"+r.Text]++
					}
				}
			}
			for _, ref := range d.Refs {
				target := ref.Target
				j, ok := owner[target]
				if !ok || i == j || target.Ref.Kind == "import" {
					continue
				}
				reason := ""
				switch {
				case ref.Call && d.Test:
					reason = "direct test call"
				case goanalysis.Changed(target, pairs[target]):
					reason = "changed " + target.Ref.Kind + " reference"
					if target.Ref.Kind == "func" {
						reason = "changed signature"
					}
				case ref.Call:
					key := ref.Key + "\n" + ref.Text
					if unchanged[key] > 0 {
						unchanged[key]--
						continue
					}
					for _, e := range p.Atom.Edits {
						if goanalysis.Touches(ref.Site.Range, e, ref.Site.Side) {
							reason = "modified call"
							break
						}
					}
				}
				if reason == "" {
					continue
				}
				parent.join(i, j)
				edges[i] = append(edges[i], model.Evidence{Reason: reason, Symbols: []model.SymbolRef{d.Ref, ref.Site, target.Ref}})
			}
		}
	}
	// An import can follow its consumers only after semantic edges have
	// established a single component. It cannot connect two components.
	for i, p := range parts {
		if len(p.ImportConsumers) == 0 || slices.ContainsFunc(p.Decls, func(d *goanalysis.Decl) bool { return d.Ref.Kind != "import" }) {
			continue
		}
		root := -1
		for _, d := range p.ImportConsumers {
			j, ok := owner[d]
			if !ok || root >= 0 && parent.root(j) != root {
				root = -1
				break
			}
			root = parent.root(j)
		}
		if root >= 0 {
			parent.join(i, root)
		}
	}
	var out []model.Cluster
	groups := map[int]int{}
	for i, p := range parts {
		root := parent.root(i)
		j, ok := groups[root]
		if !ok {
			j = len(out)
			groups[root] = j
			out = append(out, model.Cluster{Kind: "Standalone", AnalysisTier: "Go"})
		}
		c := &out[j]
		c.Atoms = append(c.Atoms, p.Atom)
		c.Evidence = append(c.Evidence, edges[i]...)
		if len(c.Evidence) > 0 {
			c.Kind = "Connected"
		}
		c.UnresolvedCount += p.Problems
		for _, d := range p.Decls {
			c.Symbols = append(c.Symbols, d.Ref)
			for _, r := range d.Refs {
				if r.Call || r.Target != nil {
					c.BoundCount++
				}
			}
			c.UnresolvedCount += d.Unresolved
		}
	}
	for i := range out {
		syms := out[i].Symbols
		if slices.ContainsFunc(syms, func(s model.SymbolRef) bool { return s.Kind != "import" }) {
			out[i].Symbols = slices.DeleteFunc(syms, func(s model.SymbolRef) bool { return s.Kind == "import" })
		}
	}
	return out
}
