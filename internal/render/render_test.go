package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/0xauditx/diffslate/internal/model"
)

func TestTerminalAndJSON(t *testing.T) {
	sym := model.SymbolRef{Name: "F", Path: "file.go", Line: 2, Side: "Before"}
	c := model.Cluster{ID: "123456", Kind: "Connected", Atoms: []model.Atom{{Path: "file.go"}}}
	for range 6 {
		c.Evidence = append(c.Evidence, model.Evidence{Reason: "modified call", Symbols: []model.SymbolRef{sym, sym, sym}})
	}
	p := &model.PlanSnapshot{Report: model.Report{Clusters: []model.Cluster{c}, Watch: []model.WatchItem{{Reason: "removed test", Before: "TestA\x1b[31m"}}}}
	var b bytes.Buffer
	if err := Write(&b, p, Options{}); err != nil {
		t.Fatal(err)
	}
	text := b.String()
	if strings.Contains(text, "\x1b") || !strings.Contains(text, "+2 more bindings") || strings.Index(text, "removed test") > strings.Index(text, "CHANGE GROUPS") {
		t.Fatal(text)
	}
	b.Reset()
	if err := Write(&b, p, Options{JSON: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(b.String(), "modified call") != 6 {
		t.Fatal("JSON lost evidence")
	}
}

func TestTerminalRangeAndRestrictions(t *testing.T) {
	a := model.TreeState{Exists: true, BlobHash: "a"}
	b := model.TreeState{Exists: true, BlobHash: "b"}
	p := &model.PlanSnapshot{ReadOnly: true, Snapshot: model.Snapshot{
		Head: "1234567890", RangeHead: "abcdef0123", Files: []model.FileState{
			{Path: "same", Head: a, Worktree: a, Status: model.Unchanged},
			{Path: "added", Worktree: a, Status: model.Untracked},
			{Path: "changed", Head: a, Worktree: b, Status: model.Unstaged},
			{Path: "deleted", Head: b, Status: model.Deleted},
		}},
		Report: model.Report{Summary: model.Summary{Unstaged: 2, Untracked: 1, Unsupported: 1}, Clusters: []model.Cluster{
			{ID: "123456", Kind: "Standalone", Atoms: []model.Atom{{Path: "added"}}, Restrictions: []string{"read-only"}},
			{ID: "abcdef", Kind: "Connected", Focus: "Focused", Atoms: []model.Atom{{Path: "changed"}, {Path: "deleted"}}, Restrictions: []string{"\"a.go\": blocked"}},
		}}}
	var bfr bytes.Buffer
	if err := Write(&bfr, p, Options{}); err != nil {
		t.Fatal(err)
	}
	text := bfr.String()
	for _, want := range []string{"(read-only)", "Range 1234567..abcdef0  Files 3  Added 1  Modified 1  Deleted 1  Fallback 1", "Standalone  1 file +", "Connected Focused  2 files +", "! \"a.go\": blocked"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []string{"Unstaged", "Untracked", "! read-only", "1 files", "Standalone   ", "\\\""} {
		if strings.Contains(text, bad) {
			t.Errorf("unexpected %q", bad)
		}
	}
	p.Snapshot.RangeHead = ""
	bfr.Reset()
	if err := Write(&bfr, p, Options{}); err != nil || !strings.Contains(bfr.String(), "Staged 0  Unstaged 2  Mixed 0  Untracked 1") {
		t.Fatal(err, bfr.String())
	}
}

func TestTerminalWatchValues(t *testing.T) {
	const tag = "json:\"id\" 'value'"
	if got := safe("\x1b[31m" + tag + "\x1b[0m"); got != tag {
		t.Errorf("unsafe quoted text %q", got)
	}
	if s := safe("x\x00\x1f\r\n\t\x7f\u0085\u009by"); strings.ContainsAny(s, "\x00\x1f\r\n\t\x7f\u0085\u009b") {
		t.Errorf("controls %q", s)
	}
	long := strings.Repeat("字", 300) + "end"
	p := &model.PlanSnapshot{Report: model.Report{Watch: []model.WatchItem{{Before: "func X(\n\tstr string)", After: long}}}}
	var b bytes.Buffer
	if err := Write(&b, p, Options{}); err != nil || !strings.Contains(b.String(), "func X( str string)") || strings.Contains(b.String(), "end") || strings.Contains(b.String(), "�") {
		t.Error("terminal value", err)
	}
	b.Reset()
	if err := Write(&b, p, Options{JSON: true}); err != nil || !strings.Contains(b.String(), long) {
		t.Error("JSON truncated", err)
	}
}
