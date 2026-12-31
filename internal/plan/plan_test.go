package plan

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/0xauditx/diffslate/internal/edit"
	"github.com/0xauditx/diffslate/internal/gitx/gittest"
	"github.com/0xauditx/diffslate/internal/model"
)

func TestMatrix(t *testing.T) {
	f := gittest.New(t, map[string]string{"mixed": "30", "staged": "s", "binary": "b", "declared": "text", "filter": "f", "mode": "m", "old": "renamed", "src": "source", "ordinary": "before", "delete": "d", "conflict": "base", ".gitattributes": "filter filter=no\ndeclared binary\n"})
	f.Stage("mixed", "60")
	f.Write("staged", "next")
	f.Stage("staged", "next")
	f.Write("binary", "\x00")
	f.Write("declared", "still plain text")
	f.Write("filter", "dirty")
	f.Write("ordinary", "after")
	f.Remove("delete")
	f.Remove("old")
	f.Write("new", "renamed")
	f.Write("copy", "source")
	f.Write("fresh", "untracked")
	if err := os.Symlink("mixed", filepath.Join(f.Dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(f.Dir, "mode"), 0755); err != nil {
		t.Fatal(err)
	}
	f.Git("", "update-index", "--add", "--cacheinfo", "160000,"+f.Git("", "rev-parse", "HEAD")+",sub")
	f.Git(fmt.Sprintf("0 %s\tconflict\n100644 %s 2\tconflict\n", strings.Repeat("0", 40), f.BlobHash([]byte("base"))), "update-index", "--index-info")
	s := f.Snap()
	p, err := Analyze(s)
	if err != nil {
		t.Fatal(err)
	}
	ro, err := New(s, p.Report, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = BuildActionPlan(ro, model.Stage, []string{ro.Report.Clusters[0].ID}, s); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, c := range p.Report.Clusters {
		ids[c.Atoms[0].Path] = c.ID
	}
	for _, name := range []string{"mixed", "staged", "binary", "declared", "filter", "mode", "old", "new", "copy", "ordinary", "delete", "conflict", "fresh", "link", "sub"} {
		if ids[name] == "" {
			t.Fatal("missing", name)
		}
		for _, op := range []model.ActionOp{model.Stage, model.Drop} {
			_, err := BuildActionPlan(p, op, []string{ids[name]}, s)
			ok := name == "ordinary" || name == "delete" || (name == "fresh" || name == "copy") && op == model.Stage
			if ok != (err == nil) {
				t.Errorf("%s %q: %v", op, name, err)
			}
		}
	}
	for _, part := range []string{"head", "index", "worktree"} {
		live := model.Clone(*s)
		switch part {
		case "head":
			live.Head = "other"
		case "index":
			live.File("ordinary").Index.BlobHash = "external"
		case "worktree":
			live.File("ordinary").Worktree.SHA256 = "external"
		}
		if _, err = BuildActionPlan(p, model.Drop, []string{ids["ordinary"]}, &live); err == nil || !strings.Contains(err.Error(), "ordinary") {
			t.Error(part, err)
		}
	}
}

func TestClosureAndDeterminism(t *testing.T) {
	f := gittest.New(t, map[string]string{"a": "1-2-3"})
	f.Write("a", "X-Y-Z")
	s := f.Snap()
	es := edit.Diff([]byte("1-2-3"), []byte("X-Y-Z"))
	atom := func(i int) model.Atom { return model.Atom{Path: "./a", Edits: []model.Edit{es[i]}} }
	report := model.Report{Clusters: []model.Cluster{{Atoms: []model.Atom{atom(1), atom(0)}}, {Atoms: []model.Atom{atom(2), atom(1)}}}}
	p, err := New(s, report, false)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(report.Clusters)
	slices.Reverse(report.Clusters[0].Atoms)
	q, err := New(s, report, false)
	if err != nil || !reflect.DeepEqual(p, q) {
		t.Fatal("unstable plan", err)
	}
	ids := []string{p.Report.Clusters[0].ID, p.Report.Clusters[1].ID}
	if _, err = BuildActionPlan(p, model.Stage, ids[:1], s); err == nil || !strings.Contains(err.Error(), "shared") {
		t.Fatal(err)
	}
	result, err := BuildActionPlan(p, model.Stage, ids, s)
	if err != nil || !bytes.Equal(result.Files[0].TargetBytes, []byte("X-Y-Z")) {
		t.Fatal(result, err)
	}
	es[0].NewBytes[0] = '!'
	if err = validate(p); err != nil {
		t.Fatal("aliased report", err)
	}
	p.Snapshot.Files[0].Worktree.Content[0] = '!'
	if err = Save(f.Repo, p); err == nil {
		t.Fatal("modified plan saved")
	}
	got, err := prefixes([]string{"abcdef01", "aaaaaa00", "abcdef02", "abcdef44"})
	if err != nil || !slices.Equal(got, []string{"abcdef01", "aaaaaa", "abcdef02", "abcdef4"}) {
		t.Fatal(got, err)
	}
}

func TestSavedCollision(t *testing.T) {
	f := gittest.New(t, map[string]string{"a": "x"})
	f.Write("a", "y")
	s := f.Snap()
	base, err := Analyze(s)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	build := func(i int) *model.PlanSnapshot {
		report := base.Report
		report.Watch = []model.WatchItem{{Reason: fmt.Sprint(i)}}
		p, err := New(s, report, false)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for i := range 30000 {
		p := build(i)
		short := p.Report.Clusters[0].ID
		j, ok := seen[short]
		if !ok {
			seen[short] = i
			continue
		}
		q := build(j)
		for _, v := range []*model.PlanSnapshot{p, q} {
			if err = Save(f.Repo, v); err != nil {
				t.Fatal(err)
			}
			if err = Save(f.Repo, v); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(f.PrivateDir(), "plans")
			for path, mode := range map[string]os.FileMode{dir: 0700, filepath.Join(dir, v.ID+".json"): 0600} {
				st, err := os.Stat(path)
				if err != nil || st.Mode().Perm() != mode {
					t.Fatal(st, err)
				}
			}
		}
		if _, _, err = Resolve(f.Repo, "", short); err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatal(err)
		}
		loaded, id, err := Resolve(f.Repo, q.ID, short)
		if err != nil || id != short || !reflect.DeepEqual(loaded, q) {
			t.Fatal("explicit plan lookup failed", err)
		}
		full := operationID(p.ID, p.Report.Clusters[0].Fingerprint)
		loaded, _, err = Resolve(f.Repo, "", full)
		if err != nil || loaded.ID != p.ID {
			t.Fatal(err)
		}
		f.Write("a", "external")
		if _, err = BuildActionPlan(loaded, model.Stage, []string{short}, f.Snap()); err == nil {
			t.Fatal("stale persisted plan accepted")
		}
		return
	}
	t.Fatal("fixture produced no collision")
}

func TestPartialUntrackedRejected(t *testing.T) {
	f := gittest.New(t, nil)
	f.Write("untracked", "ab")
	s := f.Snap()
	var r model.Report
	for i, x := range []byte("ab") {
		e := model.Edit{NewRange: model.ByteRange{Start: i, End: i + 1}, NewBytes: []byte{x}}
		r.Clusters = append(r.Clusters, model.Cluster{Atoms: []model.Atom{{Path: "untracked", Edits: []model.Edit{e}}}})
	}
	p, err := New(s, r, false)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{p.Report.Clusters[0].ID, p.Report.Clusters[1].ID}
	if _, err = BuildActionPlan(p, model.Stage, ids[:1], s); err == nil {
		t.Fatal("partial stage accepted")
	}
	a, err := BuildActionPlan(p, model.Stage, ids, s)
	if err != nil || string(a.Files[0].TargetBytes) != "ab" {
		t.Fatal("whole-file stage refused", err)
	}
}
