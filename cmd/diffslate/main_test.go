package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/0xauditx/diffslate/internal/gitx/gittest"
	"github.com/0xauditx/diffslate/internal/model"
)

func TestCLIProcess(t *testing.T) {
	if os.Getenv("DIFFSLATE_CHILD") != "yes" {
		return
	}
	os.Args = append([]string{"diffslate"}, os.Args[3:]...)
	main()
}

func invoke(f *gittest.Fixture, code int, args ...string) string {
	f.T.Helper()
	exe, err := os.Executable()
	if err != nil {
		f.T.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, append([]string{"-test.run=^TestCLIProcess$", "--"}, args...)...)
	cmd.Dir = f.Dir
	cmd.Env = append(os.Environ(), "DIFFSLATE_CHILD=yes", "GOPROXY=off", "GOTOOLCHAIN=local", "GOSUMDB=off", "NO_COLOR=1", "GORACE=atexit_sleep_ms=0")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		f.T.Fatalf("%q: %v, %s", args, err, out)
	}
	return string(out)
}

type output struct {
	PlanID          string
	ReadOnly, Saved bool
	model.Report
}

func report(f *gittest.Fixture, code int, args ...string) output {
	f.T.Helper()
	raw := invoke(f, code, append(args, "--json")...)
	var o output
	if err := json.Unmarshal([]byte(raw), &o); err != nil || o.PlanID == "" {
		f.T.Fatal(raw, err)
	}
	return o
}
func TestReviewDropStageUndo(t *testing.T) {
	f := gittest.New(t, map[string]string{"a": "old", "b": "before"})
	f.Write("a", "new")
	f.Write("b", "after")
	terminal := invoke(f, 0)
	for _, section := range []string{"VERIFICATION WATCHLIST", "CHANGE GROUPS", "FOLDED FORMATTING", "diffslate stage --dry-run"} {
		if !strings.Contains(terminal, section) || strings.Contains(terminal, "\x1b") {
			t.Fatal(terminal)
		}
	}
	p := report(f, 0)
	if !p.Saved || len(p.Clusters) != 2 || !strings.Contains(terminal, p.PlanID) {
		t.Fatal(p)
	}
	first, second := p.Clusters[0].ID, p.Clusters[1].ID
	preview := invoke(f, 0, "drop", first, "--dry-run")
	if !strings.Contains(preview, "dry-run") || f.Read("a") != "new" {
		t.Fatal(preview)
	}
	invoke(f, 0, "drop", first)
	if f.Read("a") != "old" || f.Read("b") != "after" {
		t.Fatal("drop crossed paths")
	}
	invoke(f, 0, "stage", second, "--plan", p.PlanID)
	f.AssertIndex("b", "after")
	invoke(f, 0, "undo")
	f.AssertIndex("b", "before")
	invoke(f, 0, "undo")
	if f.Read("a") != "new" {
		t.Fatal("undo")
	}
	invoke(f, 0, "recover")
	if !strings.Contains(invoke(f, 0, "version"), "v0.1-alpha") {
		t.Fatal("version")
	}
}

func TestSameFilePartialCLI(t *testing.T) {
	const old = "\xef\xbb\xbfpackage p\r\nfunc A(){println(1)}\r\n\r\nfunc B(){println(2)}"
	next := strings.NewReplacer("1", "3", "2", "4").Replace(old)
	want := strings.Replace(old, "2", "4", 1)
	f := gittest.New(t, map[string]string{"both.go": old})
	f.Write("both.go", next)
	p := report(f, 0, "--focus", "A")
	if len(p.Clusters) != 2 {
		t.Fatal(p)
	}
	var a, b string
	for _, c := range p.Clusters {
		if c.Focus == "Focused" {
			a = c.ID
		} else {
			b = c.ID
		}
	}
	invoke(f, 0, "drop", a)
	if f.Read("both.go") != want {
		t.Fatal("lost unselected bytes")
	}
	f.AssertIndex("both.go", old)
	if !strings.Contains(invoke(f, 2, "stage", b), "drift") {
		t.Fatal("stale ID")
	}
	invoke(f, 0, "undo")
	if f.Read("both.go") != next {
		t.Fatal("undo drop")
	}
	invoke(f, 0, "stage", b)
	f.AssertIndex("both.go", want)
	if f.Read("both.go") != next {
		t.Fatal("stage changed worktree")
	}
	invoke(f, 0, "undo")
	f.AssertIndex("both.go", old)
}

func TestIndexCheckGhostAndNoSave(t *testing.T) {
	const base = "package p\nconst Limit=30\n"
	f := gittest.New(t, map[string]string{"api.go": base, "go.mod": "module example.org/m\n", "x_test.go": "package p\nfunc TestRemoved(){}\n"})
	f.Stage("api.go", strings.Replace(base, "30", "60", 1))
	p := report(f, 1, "check", "--fail-on-watchlist")
	if len(p.Watch) != 1 || !strings.Contains(p.Watch[0].Before, "30") || !strings.Contains(p.Watch[0].After, "60") {
		t.Fatal(p)
	}
	q := report(f, 0, "check", "--worktree", "--fail-on-watchlist")
	if q.Summary.Mixed != 1 || len(q.Watch) != 0 {
		t.Fatal(q)
	}
	f.Stage("go.mod", "module example.org/m\ngo 1.24\n")
	f.Stage("x_test.go", "package p\n")
	r := report(f, 1, "check", "--fail-on-removed-tests")
	if len(r.Watch) != 3 {
		t.Fatal(r)
	}
	f.Write("api.go", "package p\nconst Limit = 30\n")
	expanded := report(f, 0, "--no-save", "--expand-noise")
	if expanded.Saved || len(expanded.FoldedFormatting) != 0 {
		t.Fatal(expanded)
	}
	if _, err := os.Stat(f.PrivateDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check or --no-save wrote a plan", err)
	}
}

func revision(f *gittest.Fixture, parent string) string {
	f.T.Helper()
	tree := f.Git("", "write-tree")
	who := "Test <fixture@example.org> 1700000000 +0000"
	body := fmt.Sprintf("tree %s\nparent %s\nauthor %s\ncommitter %s\n\nfixture\n", tree, parent, who, who)
	return f.Git(body, "hash-object", "-t", "commit", "-w", "--stdin")
}

func TestTwoAndThreeDotReadOnly(t *testing.T) {
	f := gittest.New(t, map[string]string{"v.go": "package p\nconst V=1"})
	base := f.Git("", "rev-parse", "HEAD")
	f.Stage("v.go", "package p\nconst V=2")
	mainRev := revision(f, base)
	f.Git("", "update-ref", "HEAD", mainRev)
	f.Stage("v.go", "package p\nconst V=3")
	branch := revision(f, base)
	f.Write("v.go", "unrelated local edit")
	for _, tc := range []struct{ expr, old, next string }{{"main~1...main", "1", "2"}, {"main.." + branch, "2", "3"}, {"main..." + branch, "1", "3"}} {
		p := report(f, 0, tc.expr)
		if !p.ReadOnly || len(p.Watch) != 1 || !strings.HasSuffix(p.Watch[0].Before, tc.old) || !strings.HasSuffix(p.Watch[0].After, tc.next) {
			t.Fatal(tc, p)
		}
		for _, op := range []string{"stage", "drop"} {
			if !strings.Contains(invoke(f, 2, op, "--plan", p.PlanID, p.Clusters[0].ID), "read-only") {
				t.Fatal("range write not rejected")
			}
		}
	}
	f.AssertIndex("v.go", "package p\nconst V=3")
	if f.Read("v.go") != "unrelated local edit" {
		t.Fatal("range touched worktree")
	}
}
