// Package watch computes review facts from both complete worlds, before any
// presentation folding or focus selection.
package watch

import (
	"bytes"
	"cmp"
	"fmt"
	"go/scanner"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/0xauditx/diffslate/internal/analyze/golang"
	"github.com/0xauditx/diffslate/internal/edit"
	"github.com/0xauditx/diffslate/internal/model"
)

const RemovedTest = "removed test"

func item(r model.SymbolRef, reason, before, after string) model.WatchItem {
	return model.WatchItem{Path: r.Path, Line: r.Line, Column: r.Column, Side: r.Side, Reason: reason, Before: before, After: after}
}

func assertions(d *golang.Decl) int {
	n := 0
	for _, r := range d.Refs {
		if r.Assertion {
			n++
		}
	}
	return n
}

// Compare the body in source order, excluding comments and blank lines.
// Keep line terminators for DiffLines so appending a member doesn't change
// the preceding member's identity.
func typeLines(signature string) (string, []byte, int) {
	header, body, _ := strings.Cut(signature, "{")
	header = strings.Join(strings.Fields(header), " ")
	src := []byte(strings.TrimSuffix(body, "}"))
	var scan scanner.Scanner
	file := token.NewFileSet().AddFile("", -1, len(src))
	scan.Init(file, src, nil, scanner.ScanComments)
	for {
		pos, t, _ := scan.Scan()
		if t == token.EOF {
			break
		}
		if t != token.COMMENT {
			continue
		}
		comment := src[file.Offset(pos):]
		end := bytes.IndexByte(comment, '\n')
		if bytes.HasPrefix(comment, []byte("/*")) {
			end = bytes.Index(comment, []byte("*/")) + 2
		}
		if end < 0 {
			end = len(comment)
		}
		for i := range comment[:end] {
			if comment[i] != '\n' {
				comment[i] = ' '
			}
		}
	}
	var lines bytes.Buffer
	count := 0
	for line := range strings.SplitSeq(string(src), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines.WriteString(line)
			lines.WriteByte('\n')
			count++
		}
	}
	return header, lines.Bytes(), count
}

func typeSummary(before, after string) (string, string) {
	oldHeader, oldBody, oldCount := typeLines(before)
	newHeader, newBody, newCount := typeLines(after)
	var removed, added []string
	for _, e := range edit.DiffLines(oldBody, newBody) {
		for line := range bytes.Lines(e.OldBytes) {
			removed = append(removed, strings.TrimSpace(string(line)))
		}
		for line := range bytes.Lines(e.NewBytes) {
			added = append(added, strings.TrimSpace(string(line)))
		}
	}
	describe := func(header string, changes []string, count int) string {
		if len(changes) == 0 {
			if count == 1 {
				return header + " (1 body line)"
			}
			return fmt.Sprintf("%s (%d body lines)", header, count)
		}
		if len(changes) > 3 {
			changes = append(changes[:3], fmt.Sprintf("+%d more", len(changes)-3))
		}
		return header + " { " + strings.Join(changes, ", ") + " }"
	}
	return describe(oldHeader, removed, oldCount), describe(newHeader, added, newCount)
}

func compare(old, next *golang.Decl) []model.WatchItem {
	var out []model.WatchItem
	if next == nil && old.Test {
		out = append(out, item(old.Ref, RemovedTest, old.Ref.Name, "absent"))
	}
	if next != nil && old.Exported && next.Exported && !old.Test {
		if old.Ref.Kind == "const" && old.Value != next.Value && old.Value != "" && next.Value != "" && old.Value != "unknown" && next.Value != "unknown" {
			out = append(out, item(next.Ref, "exported constant changed", old.Ref.Name+" = "+old.Value, next.Ref.Name+" = "+next.Value))
		} else if (old.Ref.Kind == "func" || old.Ref.Kind == "type") && golang.Changed(old, next) {
			before, after := old.Signature, next.Signature
			if old.Ref.Kind == "type" && (strings.Contains(before, "\n") || strings.Contains(after, "\n")) {
				before, after = typeSummary(before, after)
			}
			out = append(out, item(next.Ref, "exported signature changed", before, after))
		}
	}
	if next != nil && old.Test {
		a, b := assertions(old), assertions(next)
		if b < a {
			out = append(out, item(next.Ref, "assertions decreased in "+next.Ref.Name, strconv.Itoa(a), strconv.Itoa(b)))
		}
	}
	if next == nil {
		return out
	}
	present := map[string]bool{}
	for _, ref := range next.Refs {
		if ref.Call {
			present[ref.Key] = true
		}
	}
	for _, ref := range old.Refs {
		if !ref.Call || ref.Target == nil || present[ref.Key] {
			continue
		}
		present[ref.Key] = true
		out = append(out, item(ref.Site, "removed direct call", old.Ref.Name+" -> "+ref.Key, "absent"))
	}
	return out
}

func matchTests(a, b *golang.World, pairs map[*golang.Decl]*golang.Decl) {
	// Consume each newly introduced test at most once. Existing identical
	// siblings cannot mask removal of a different test.
	for _, d := range a.Decls {
		if !d.Test || pairs[d] != nil {
			continue
		}
		for _, e := range b.Decls {
			if !e.Test || pairs[e] != nil {
				continue
			}
			if d.Body != "" && d.Body == e.Body || d.Ref.Name == e.Ref.Name {
				pairs[d] = e
				pairs[e] = d
				break
			}
		}
	}
}

func Analyze(s *model.Snapshot, edits map[string][]model.Edit, a, b *golang.World) []model.WatchItem {
	var out []model.WatchItem
	pairs := golang.Pairs(a, b)
	matchTests(a, b, pairs)
	for _, old := range a.Decls {
		if len(edits[old.Ref.Path]) == 0 || old.Ref.Kind == "import" {
			continue
		}
		next := pairs[old]
		if f := b.Files[old.Ref.Path]; f != nil && !f.Active {
			continue
		}
		out = append(out, compare(old, next)...)
	}
	for _, d := range b.Decls {
		if len(edits[d.Ref.Path]) == 0 {
			continue
		}
		existing := map[string]int{}
		if old := pairs[d]; old != nil {
			for _, r := range old.Refs {
				if r.Skip {
					existing[r.Key]++
				}
			}
		}
		for _, r := range d.Refs {
			if !r.Skip {
				continue
			}
			if existing[r.Key] > 0 {
				existing[r.Key]--
				continue
			}
			out = append(out, item(r.Site, "added test skip", "absent", d.Ref.Name+" -> "+r.Site.Name))
		}
	}
	for _, f := range s.Files {
		es := edits[f.Path]
		if len(es) == 0 || f.Head.Equal(f.Worktree) {
			continue
		}
		base := path.Base(f.Path)
		if slices.Contains([]string{"go.mod", "go.sum", "package.json", "Dockerfile"}, base) || strings.HasPrefix(f.Path, ".github/workflows/") {
			e := es[0]
			side, line := "After", lineAt(f.Worktree.Content, e.NewRange.Start)
			if len(e.NewBytes) == 0 {
				side, line = "Before", lineAt(f.Head.Content, e.OldRange.Start)
			}
			evidence := func(state model.TreeState) string {
				if !state.Exists {
					return "absent"
				}
				return state.SHA256
			}
			out = append(out, model.WatchItem{Path: f.Path, Side: side, Line: line, Column: 1, Reason: "dependency or CI file changed", Before: evidence(f.Head), After: evidence(f.Worktree)})
		}
		if !f.Binary {
			out = append(out, directives(f)...)
		}
	}
	slices.SortFunc(out, func(x, y model.WatchItem) int {
		return cmp.Or(strings.Compare(x.Path, y.Path), cmp.Compare(x.Line, y.Line), cmp.Compare(x.Column, y.Column), strings.Compare(x.Reason, y.Reason), strings.Compare(x.Before, y.Before), strings.Compare(x.After, y.After))
	})
	return out
}

func lineAt(src []byte, pos int) int { return 1 + bytes.Count(src[:pos], []byte{'\n'}) }

var suppression = regexp.MustCompile(`//nolint\b|//go:build\b|//\s*\+build\b|@ts-(ignore|expect-error)\b|eslint-disable\b|#\s*(noqa\b|type:\s*ignore\b)`)

func directives(f model.FileState) []model.WatchItem {
	var out []model.WatchItem
	seen := map[string]int{}
	for side, state := range []model.TreeState{f.Head, f.Worktree} {
		for _, line := range directiveLines(f.Path, state.Content) {
			for _, loc := range suppression.FindAllIndex(line.data, -1) {
				key := string(bytes.TrimSpace(line.data[loc[0]:]))
				if side == 0 {
					seen[key]++
					continue
				}
				if seen[key] > 0 {
					seen[key]--
					continue
				}
				out = append(out, model.WatchItem{Path: f.Path, Line: line.number, Column: loc[0] + line.column, Side: "After", Reason: fmt.Sprintf("added directive %s", line.data[loc[0]:loc[1]]), Before: "absent", After: key})
			}
		}
	}
	return out
}

type sourceLine struct {
	data           []byte
	number, column int
}

// Scan Go comments only, so directive-shaped string literals are not facts.
func directiveLines(name string, src []byte) []sourceLine {
	var lines []sourceLine
	if !strings.HasSuffix(name, ".go") {
		for i, data := range bytes.Split(src, []byte{'\n'}) {
			lines = append(lines, sourceLine{data, i + 1, 1})
		}
		return lines
	}
	var scan scanner.Scanner
	file := token.NewFileSet().AddFile(name, -1, len(src))
	scan.Init(file, src, nil, scanner.ScanComments)
	for {
		pos, t, lit := scan.Scan()
		if t == token.EOF {
			break
		}
		if t == token.COMMENT && strings.HasPrefix(lit, "//") {
			p := file.PositionFor(pos, false)
			lines = append(lines, sourceLine{[]byte(lit), p.Line, p.Column})
		}
	}
	return lines
}
