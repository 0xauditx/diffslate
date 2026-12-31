package gitx_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xauditx/diffslate/internal/gitx"
	"github.com/0xauditx/diffslate/internal/gitx/gittest"
	"github.com/0xauditx/diffslate/internal/model"
)

func TestThreeTrees(t *testing.T) {
	f := gittest.New(t, map[string]string{"ghost": "30", "staged": "s", "deleted": "d", "mode": "m", "normal": "n", "old": "old\nstable\n", "source": "copy", "conflict": "base", "filtered": "before", ".gitattributes": "filtered filter=blocked\n"})
	f.Stage("ghost", "60")
	f.Stage("staged", "s2")
	f.Write("staged", "s2")
	f.Remove("deleted")
	if err := os.Chmod(filepath.Join(f.Dir, "mode"), 0755); err != nil {
		t.Fatal(err)
	}
	f.Write("normal", "n2")
	f.Write("二进制", "\x00raw")
	f.Write("filtered", "after")
	f.Remove("old")
	f.Write("new", "NEW\nstable\n")
	f.Write("template", "copy")
	f.Write("copy", "copy")
	f.Stage("copy", "copy")
	f.Write("-中文\t\n", "\xef\xbb\xbfnew\r\n")
	if err := os.Symlink("normal", filepath.Join(f.Dir, "link")); err != nil {
		t.Fatal(err)
	}
	head := f.Git("", "rev-parse", "HEAD")
	f.Git("", "update-index", "--add", "--cacheinfo", "160000,"+head+",sub")
	a := f.Git("a", "hash-object", "-w", "--stdin")
	b := f.Git("b", "hash-object", "-w", "--stdin")
	f.Git(fmt.Sprintf("0 %s\tconflict\n100644 %s 2\tconflict\n100644 %s 3\tconflict\n", strings.Repeat("0", 40), a, b), "update-index", "--index-info")
	s := f.Snap()
	for name, want := range map[string]model.FileStatus{"ghost": model.Mixed, "staged": model.Staged, "deleted": model.Deleted, "mode": model.ModeChanged, "normal": model.Unstaged, "二进制": model.Binary, "old": model.Renamed, "new": model.Renamed, "copy": model.Copied, "conflict": model.Conflicted, "-中文\t\n": model.Untracked, "link": model.StatusSymlink, "sub": model.StatusSubmodule, "template": model.Untracked} {
		got := s.File(name)
		if got == nil || got.Status != want {
			t.Errorf("%q want %s got %+v", name, want, got)
		}
	}
	g := s.File("ghost")
	if !g.Head.Equal(g.Worktree) || string(g.Index.Content) != "60" || !g.Staged || !g.Unstaged {
		t.Fatal(g)
	}
	if !s.File("filtered").HasFilter {
		t.Fatal("filter missed")
	}
	if _, err := f.IndexHash("conflict"); err == nil {
		t.Fatal("conflict accepted")
	}
	f.AssertIndex("staged", "s2")
}

func TestUnbornAndWorktree(t *testing.T) {
	f := gittest.New(t, nil)
	if s := f.Snap(); s.Head != "" || len(s.Files) != 0 {
		t.Fatal(s)
	}
	f.Write("a", "one")
	if f.Snap().File("a").Status != model.Untracked {
		t.Fatal("untracked missing")
	}
	f.Stage("a", "one")
	if f.Snap().File("a").Status != model.Staged {
		t.Fatal("initial index missing")
	}
	f.Seed()
	dir := filepath.Join(t.TempDir(), "linked")
	f.Git("", "worktree", "add", "--detach", "--no-checkout", dir, "HEAD")
	r, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r.PrivateDir() == f.PrivateDir() || !strings.Contains(r.PrivateDir(), "/worktrees/") {
		t.Fatal("shared private directory")
	}
	if err = r.UpdateIndex("a", model.TreeState{Exists: true, Mode: 0100644, Content: []byte("linked")}); err != nil {
		t.Fatal(err)
	}
	f.AssertIndex("a", "one")
	s, err := r.Snapshot()
	if err != nil || string(s.File("a").Index.Content) != "linked" {
		t.Fatal(s, err)
	}
}

func TestSafePathAndHash(t *testing.T) {
	f := gittest.New(t, nil)
	if err := os.Symlink(t.TempDir(), filepath.Join(f.Dir, "outside")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../x", ".git/HEAD", "outside/file", "/x", "a/../b", "\xff"} {
		if _, err := f.Path(p); err == nil {
			t.Fatal(p)
		}
	}
	f.Stage("-a,b", "\x00\r\n")
	f.AssertIndex("-a,b", "\x00\r\n")
	if err := f.UpdateIndex("-a,b", model.TreeState{}); err != nil {
		t.Fatal(err)
	}
	if id, err := f.IndexHash("-a,b"); err != nil || id != "" {
		t.Fatal(id, err)
	}
}

func TestCachedMoveAndFilterHistory(t *testing.T) {
	f := gittest.New(t, map[string]string{"old": "move me", "filtered": "a", ".gitattributes": "filtered filter=driver\n", "raw": "binary\x00"})
	f.Remove("old")
	f.Write("new", "move me")
	if err := f.UpdateIndex("old", model.TreeState{}); err != nil {
		t.Fatal(err)
	}
	f.Stage("new", "move me")
	f.Write(".gitattributes", "")
	f.Stage(".gitattributes", "")
	f.Write("filtered", "b")
	s := f.Snap()
	if !s.File("old").Renamed || !s.File("new").Renamed || s.File("new").SourcePath != "old" {
		t.Fatal("cached rename missed")
	}
	if !s.File("filtered").HasFilter {
		t.Fatal("HEAD filter missed")
	}
	if !s.File("raw").Binary || s.File("raw").Status != model.Unchanged {
		t.Fatal("unchanged binary listed as change")
	}
}
