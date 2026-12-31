package tx

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xauditx/diffslate/internal/edit"
	"github.com/0xauditx/diffslate/internal/gitx"
	"github.com/0xauditx/diffslate/internal/gitx/gittest"
	"github.com/0xauditx/diffslate/internal/model"
	"github.com/0xauditx/diffslate/internal/plan"
)

func analyze(f *gittest.Fixture) *model.PlanSnapshot {
	f.T.Helper()
	p, err := plan.Analyze(f.Snap())
	if err != nil {
		f.T.Fatal(err)
	}
	return p
}
func action(f *gittest.Fixture, p *model.PlanSnapshot, op model.ActionOp, paths ...string) *model.ActionPlan {
	f.T.Helper()
	var ids []string
	for _, name := range paths {
		for _, c := range p.Report.Clusters {
			if c.Atoms[0].Path == name {
				ids = append(ids, c.ID)
			}
		}
	}
	if len(ids) != len(paths) {
		f.T.Fatal("missing clusters", paths)
	}
	a, err := plan.BuildActionPlan(p, op, ids, f.Snap())
	if err != nil {
		f.T.Fatal(err)
	}
	return a
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestIndependentAndUndo(t *testing.T) {
	const orig = "\xef\xbb\xbf一\r\n二\r\n三"
	const changed = "\xef\xbb\xbf一\r\n改\r\n三!"
	f := gittest.New(t, map[string]string{"中文": orig, "b": "base", "staged": "prior"})
	f.Write("中文", changed)
	f.Write("b", "other")
	f.Stage("staged", "do not touch")
	must(t, os.Chmod(filepath.Join(f.Dir, "中文"), 0640))
	p := analyze(f)
	a := action(f, p, model.Drop, "中文")
	a.DryRun = true
	must(t, Apply(f.Repo, a))
	if _, err := os.Stat(f.PrivateDir()); !errors.Is(err, os.ErrNotExist) || f.Read("中文") != changed {
		t.Fatal("dry-run wrote data")
	}
	a.DryRun = false
	must(t, Apply(f.Repo, a))
	if f.Read("中文") != orig {
		t.Fatal("drop")
	}
	st, err := os.Stat(filepath.Join(f.Dir, "中文"))
	must(t, err)
	if st.Mode().Perm() != 0640 {
		t.Fatal(st.Mode())
	}
	f.AssertIndex("staged", "do not touch")
	must(t, Apply(f.Repo, action(f, p, model.Stage, "b")))
	f.AssertIndex("b", "other")
	f.AssertIndex("staged", "do not touch")
	f.Stage("b", "external")
	if err = Undo(f.Repo, false); err == nil {
		t.Fatal("index overwrite")
	}
	f.AssertIndex("b", "external")
	must(t, Undo(f.Repo, true))
	f.AssertIndex("b", "base")
	f.Write("中文", "external")
	if err = Undo(f.Repo, false); err == nil || f.Read("中文") != "external" {
		t.Fatal("worktree overwrite")
	}
	must(t, Undo(f.Repo, true))
	if f.Read("中文") != changed {
		t.Fatal("undo")
	}
	f.AssertIndex("staged", "do not touch")
	if err = Undo(f.Repo, false); err == nil {
		t.Fatal("undid an undo")
	}
}

func TestSamePathPartialAndDrift(t *testing.T) {
	f := gittest.New(t, map[string]string{"a": "\xef\xbb\xbfA\r\nrepeat\r\nrepeat\r\nB"})
	f.Write("a", "\xef\xbb\xbfX\r\nrepeat\r\nrepeat\r\nY")
	s := f.Snap()
	state := s.File("a")
	es := edit.Diff(state.Index.Content, state.Worktree.Content)
	if len(es) != 2 {
		t.Fatal(es)
	}
	var report model.Report
	for _, e := range es {
		report.Clusters = append(report.Clusters, model.Cluster{Atoms: []model.Atom{{Path: "a", Edits: []model.Edit{e}}}})
	}
	p, err := plan.New(s, report, false)
	must(t, err)
	var first, last string
	for _, c := range p.Report.Clusters {
		if string(c.Atoms[0].Edits[0].OldBytes) == "A" {
			first = c.ID
		} else {
			last = c.ID
		}
	}
	stage, err := plan.BuildActionPlan(p, model.Stage, []string{first}, s)
	must(t, err)
	drop, err := plan.BuildActionPlan(p, model.Drop, []string{last}, s)
	must(t, err)
	const want = "\xef\xbb\xbfX\r\nrepeat\r\nrepeat\r\nB"
	if string(stage.Files[0].TargetBytes) != want || string(drop.Files[0].TargetBytes) != want {
		t.Fatal("projection")
	}
	must(t, Apply(f.Repo, drop))
	if f.Read("a") != want {
		t.Fatal("unselected bytes changed")
	}
	if _, err = plan.BuildActionPlan(p, model.Stage, []string{first}, f.Snap()); err == nil || !strings.Contains(err.Error(), "re-analyze") {
		t.Fatal(err)
	}
	if err = Apply(f.Repo, stage); err == nil {
		t.Fatal("stale action accepted")
	}
	must(t, Undo(f.Repo, false))
	must(t, Apply(f.Repo, stage))
	f.AssertIndex("a", want)
	if f.Read("a") != string(state.Worktree.Content) {
		t.Fatal("stage mutated worktree")
	}
}

func TestExistenceAndMultiPath(t *testing.T) {
	f := gittest.New(t, map[string]string{"remove": "abc\r\n", "empty": ""})
	f.Remove("remove")
	f.Remove("empty")
	p := analyze(f)
	must(t, Apply(f.Repo, action(f, p, model.Drop, "remove", "empty")))
	if f.Read("remove") != "abc\r\n" || f.Read("empty") != "" {
		t.Fatal("restore")
	}
	must(t, Undo(f.Repo, false))
	for _, name := range []string{"empty", "remove"} {
		if _, err := os.Stat(filepath.Join(f.Dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("undo recreated", name)
		}
	}
	must(t, Apply(f.Repo, action(f, p, model.Stage, "remove", "empty")))
	for _, name := range []string{"empty", "remove"} {
		if id, err := f.IndexHash(name); err != nil || id != "" {
			t.Fatal(id, err)
		}
	}
	must(t, Undo(f.Repo, false))
	f.AssertIndex("remove", "abc\r\n")
	f.AssertIndex("empty", "")
}

func TestUntrackedStage(t *testing.T) {
	f := gittest.New(t, nil)
	f.Write("-空", "")
	f.Write("nested/中文", "\xef\xbb\xbf\r\n")
	must(t, Apply(f.Repo, action(f, analyze(f), model.Stage, "-空", "nested/中文")))
	f.AssertIndex("-空", "")
	f.AssertIndex("nested/中文", "\xef\xbb\xbf\r\n")
	must(t, Undo(f.Repo, false))
	for _, name := range []string{"-空", "nested/中文"} {
		if id, err := f.IndexHash(name); err != nil || id != "" {
			t.Fatal(id, err)
		}
	}
	if f.Read("-空") != "" || f.Read("nested/中文") != "\xef\xbb\xbf\r\n" {
		t.Fatal("undo changed files")
	}
}

func TestRecoverAndLock(t *testing.T) {
	for _, op := range []model.ActionOp{model.Stage, model.Drop} {
		t.Run(string(op), func(t *testing.T) {
			f := gittest.New(t, map[string]string{"a": "old-a", "b": "old-b"})
			f.Write("a", "new-a")
			f.Write("b", "new-b")
			a := action(f, analyze(f), op, "a", "b")
			injected := errors.New("interrupted")
			err := Apply(f.Repo, a, Options{FailAfterApplyFile: func(n int) error {
				if n != 1 {
					t.Fatal("continued after failure")
				}
				if err := Apply(f.Repo, a); !errors.Is(err, ErrLocked) {
					t.Fatal("concurrent apply", err)
				}
				if err := Recover(f.Repo); !errors.Is(err, ErrLocked) {
					t.Fatal("concurrent recovery", err)
				}
				return injected
			}})
			if !errors.Is(err, injected) {
				t.Fatal(err)
			}
			if err = Apply(f.Repo, a); !errors.Is(err, ErrRecovery) {
				t.Fatal("write not blocked", err)
			}
			if err = Undo(f.Repo, true); !errors.Is(err, ErrRecovery) {
				t.Fatal("undo not blocked", err)
			}
			dir := filepath.Join(f.PrivateDir(), "tx")
			records, err := readJournal(dir)
			must(t, err)
			if len(records) != 1 || records[0].State != model.RecoveryRequired || len(records[0].Files) != 2 {
				t.Fatal(records)
			}
			base := filepath.Join(dir, records[0].ID)
			for name, mode := range map[string]os.FileMode{dir: 0700, base: 0700, filepath.Join(base, "record.json"): 0600} {
				st, err := os.Stat(name)
				must(t, err)
				if st.Mode().Perm() != mode {
					t.Fatal(st.Mode())
				}
			}
			f.Write("b", "external")
			if err = Recover(f.Repo); err == nil || !strings.Contains(err.Error(), "\"b\"") {
				t.Fatal("unknown change accepted", err)
			}
			if op == model.Stage {
				f.AssertIndex("a", "new-a")
			} else if f.Read("a") != "old-a" {
				t.Fatal("partial recovery")
			}
			if f.Read("b") != "external" {
				t.Fatal("external data lost")
			}
			f.Write("b", "new-b")
			must(t, Recover(f.Repo))
			must(t, Recover(f.Repo))
			f.AssertIndex("a", "old-a")
			f.AssertIndex("b", "old-b")
			if f.Read("a") != "new-a" || f.Read("b") != "new-b" {
				t.Fatal("recovery lost data")
			}
			must(t, Apply(f.Repo, a))
			must(t, Undo(f.Repo, false))
			f.AssertIndex("a", "old-a")
			f.AssertIndex("b", "old-b")
			if f.Read("a") != "new-a" || f.Read("b") != "new-b" {
				t.Fatal("undo lost data")
			}
		})
	}
}

func TestAbruptExit(t *testing.T) {
	if dir := os.Getenv("DIFFSLATE_TEST_CRASH_DIR"); dir != "" {
		repo, err := gitx.Open(dir)
		must(t, err)
		f := &gittest.Fixture{Repo: repo, T: t, Dir: dir}
		p, err := plan.Load(repo, os.Getenv("DIFFSLATE_TEST_PLAN"))
		must(t, err)
		a := action(f, p, model.Drop, "a", "b")
		must(t, Apply(repo, a, Options{FailAfterApplyFile: func(int) error { os.Exit(43); return nil }}))
		t.Fatal("did not exit")
	}
	f := gittest.New(t, map[string]string{"a": "A", "b": "B"})
	f.Write("a", "\xef\xbb\xbfA\r\n")
	f.Write("b", "B!")
	p := analyze(f)
	must(t, plan.Save(f.Repo, p))
	exe, err := os.Executable()
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAbruptExit$")
	cmd.Env = append(os.Environ(), "DIFFSLATE_TEST_CRASH_DIR="+f.Dir, "DIFFSLATE_TEST_PLAN="+p.ID)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 43 {
		t.Fatalf("child: %v %s", err, output)
	}
	if f.Read("a") != "A" || f.Read("b") != "B!" {
		t.Fatal("did not interrupt mid-apply")
	}
	if err = Undo(f.Repo, false); !errors.Is(err, ErrRecovery) {
		t.Fatal(err)
	}
	must(t, Recover(f.Repo))
	if f.Read("a") != "\xef\xbb\xbfA\r\n" || f.Read("b") != "B!" {
		t.Fatal("not restored")
	}
}

func TestImmutableActionAndMissingBackup(t *testing.T) {
	f := gittest.New(t, map[string]string{"a": "old", "b": "second"})
	f.Write("a", "edited")
	f.Write("b", "another")
	a := action(f, analyze(f), model.Drop, "a", "b")
	partial := model.Clone(*a)
	partial.Files = partial.Files[:1]
	if err := Apply(f.Repo, &partial); err == nil {
		t.Fatal("allowed partial transaction")
	}
	if f.Read("a") != "edited" {
		t.Fatal("mutated")
	}
	err := Apply(f.Repo, a, Options{FailAfterApplyFile: func(int) error { return errors.New("stop") }})
	if !errors.Is(err, ErrRecovery) {
		t.Fatal(err)
	}
	dir := filepath.Join(f.PrivateDir(), "tx")
	records, err := readJournal(dir)
	must(t, err)
	must(t, os.Remove(filepath.Join(dir, records[0].ID, "record.json")))
	if err = Recover(f.Repo); !errors.Is(err, ErrRecovery) {
		t.Fatal("missing backup ignored", err)
	}
	if err = Apply(f.Repo, a); !errors.Is(err, ErrRecovery) {
		t.Fatal("new write allowed", err)
	}
}

func TestStageSimilarUntracked(t *testing.T) {
	common := strings.Repeat("template\r\n", 50)
	f := gittest.New(t, map[string]string{"old": common + "old"})
	f.Write("new", common+"new")
	must(t, Apply(f.Repo, action(f, analyze(f), model.Stage, "new")))
	f.AssertIndex("new", common+"new")
	f.AssertIndex("old", common+"old")
}
