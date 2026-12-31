// Package render presents immutable plans without exposing unrelated snapshot data.
package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/0xauditx/diffslate/internal/model"
)

type Options struct{ JSON, ExpandNoise, Saved bool }

func Write(w io.Writer, p *model.PlanSnapshot, opts Options) error {
	r := p.Report
	if opts.JSON {
		if opts.ExpandNoise {
			r.Clusters = slices.Concat(r.Clusters, r.FoldedFormatting)
			r.FoldedFormatting = nil
		}
		return json.NewEncoder(w).Encode(struct {
			PlanID          string
			ReadOnly, Saved bool
			model.Report
		}{p.ID, p.ReadOnly, opts.Saved, r})
	}
	var buf strings.Builder
	state := ""
	if p.ReadOnly {
		state = " (read-only)"
	} else if !opts.Saved {
		state = " (unsaved)"
	}
	s := r.Summary
	fmt.Fprintf(&buf, "Plan %s%s\n", p.ID, state)
	if p.ReadOnly && p.Snapshot.RangeHead != "" {
		added, modified, deleted := 0, 0, 0
		for _, f := range p.Snapshot.Files {
			switch {
			case f.Head.Equal(f.Worktree):
				continue
			case !f.Head.Exists:
				added++
			case !f.Worktree.Exists:
				deleted++
			default:
				modified++
			}
		}
		fmt.Fprintf(&buf, "Range %.7s..%.7s  Files %d  Added %d  Modified %d  Deleted %d  Fallback %d\n", p.Snapshot.Head, p.Snapshot.RangeHead, added+modified+deleted, added, modified, deleted, s.Unsupported)
	} else {
		fmt.Fprintf(&buf, "Staged %d  Unstaged %d  Mixed %d  Untracked %d  Fallback %d\n", s.Staged, s.Unstaged, s.Mixed, s.Untracked, s.Unsupported)
	}
	fmt.Fprintf(&buf, "\nVERIFICATION WATCHLIST (%d)\n", len(r.Watch))
	for _, v := range r.Watch {
		fmt.Fprintf(&buf, "  %s:%d:%d [%s] %s  %s -> %s\n", safe(v.Path), v.Line, v.Column, v.Side, safe(v.Reason), watchValue(v.Before), watchValue(v.After))
	}
	fmt.Fprintf(&buf, "\nCHANGE GROUPS (%d)\n", len(r.Clusters))
	for _, c := range r.Clusters {
		group(&buf, c, false, p.ReadOnly)
	}
	fmt.Fprintf(&buf, "\nFOLDED FORMATTING (%d)\n", len(r.FoldedFormatting))
	for _, c := range r.FoldedFormatting {
		if opts.ExpandNoise {
			group(&buf, c, true, p.ReadOnly)
		} else {
			fmt.Fprintf(&buf, "  %s  %s  (use --expand-noise)\n", c.ID, safe(c.Atoms[0].Path))
		}
	}
	if opts.Saved && !p.ReadOnly {
		for _, c := range slices.Concat(r.Clusters, r.FoldedFormatting) {
			if !c.CanStage && !c.CanDrop {
				continue
			}
			if c.CanStage {
				fmt.Fprintf(&buf, "\ndiffslate stage --dry-run --plan %s %s\n", p.ID, c.ID)
			}
			if c.CanDrop {
				fmt.Fprintf(&buf, "diffslate drop --dry-run --plan %s %s\n", p.ID, c.ID)
			}
			break
		}
	}
	_, err := io.WriteString(w, buf.String())
	return err
}

var ansiCSI = regexp.MustCompile(`(?:\x1b\[|\x{009b})[0-?]*[ -/]*[@-~]`)

func safe(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, ansiCSI.ReplaceAllString(s, ""))
}

func watchValue(s string) string {
	value := []rune(strings.Join(strings.Fields(safe(s)), " "))
	const limit = 160
	if len(value) > limit {
		return string(value[:limit-1]) + "…"
	}
	return string(value)
}

func lines(data []byte) int {
	n := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		n++
	}
	return n
}
func group(b *strings.Builder, c model.Cluster, expanded, readOnly bool) {
	var paths, names []string
	added, removed := 0, 0
	for _, a := range c.Atoms {
		if !slices.Contains(paths, a.Path) {
			paths = append(paths, a.Path)
		}
		for _, e := range a.Edits {
			added += lines(e.NewBytes)
			removed += lines(e.OldBytes)
		}
	}
	for _, sym := range c.Symbols {
		if !slices.Contains(names, sym.Name) {
			names = append(names, sym.Name)
		}
	}
	kind := c.Kind
	if c.Focus != "" {
		kind += " " + c.Focus
	}
	unit := "files"
	if len(paths) == 1 {
		unit = "file"
	}
	fmt.Fprintf(b, "  %s  %s  %d %s +%d -%d  %s  bound %d unresolved %d\n", c.ID, kind, len(paths), unit, added, removed, c.AnalysisTier, c.BoundCount, c.UnresolvedCount)
	if len(names) > 6 {
		names = append(names[:6], fmt.Sprintf("+%d more", len(names)-6))
	}
	fmt.Fprintf(b, "    %s  %s\n", safe(strings.Join(paths, ", ")), safe(strings.Join(names, ", ")))
	for i, e := range c.Evidence {
		if i == 4 {
			fmt.Fprintf(b, "    +%d more bindings (see --json)\n", len(c.Evidence)-i)
			break
		}
		a, site, t := e.Symbols[0], e.Symbols[1], e.Symbols[2]
		fmt.Fprintf(b, "    %s %s:%d  %s -> %s  (%s)\n", site.Side, safe(site.Path), site.Line, safe(a.Name), safe(t.Name), e.Reason)
	}
	for _, reason := range c.Restrictions {
		if readOnly && reason == "read-only" {
			continue
		}
		fmt.Fprintf(b, "    ! %s\n", safe(reason))
	}
	if expanded {
		for _, a := range c.Atoms {
			for _, e := range a.Edits {
				fmt.Fprintf(b, "    -%q\n    +%q\n", e.OldBytes, e.NewBytes)
			}
		}
	}
}
