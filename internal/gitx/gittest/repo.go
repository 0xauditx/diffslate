// Package gittest creates offline fixtures using Git plumbing only.
package gittest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xauditx/diffslate/internal/gitx"
	"github.com/0xauditx/diffslate/internal/model"
)

type Fixture struct {
	*gitx.Repo
	T   *testing.T
	Dir string
}

func New(t *testing.T, files map[string]string) *Fixture {
	t.Helper()
	f := &Fixture{T: t, Dir: t.TempDir()}
	f.Git("", "init", "-q", "--template=", "-b", "main")
	r, err := gitx.Open(f.Dir)
	if err != nil {
		t.Fatal(err)
	}
	f.Repo = r
	if files != nil {
		for name, b := range files {
			f.Write(name, b)
			f.Stage(name, b)
		}
		f.Seed()
	}
	return f
}

func (f *Fixture) Git(input string, args ...string) string {
	f.T.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-pager", "--no-lazy-fetch", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "diff.external="}, args...)...)
	cmd.Dir = f.Dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "LC_ALL=C"}
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		f.T.Fatalf("%v: %v %s", args, err, stderr.String())
	}
	return strings.TrimSuffix(string(b), "\n")
}

func (f *Fixture) Seed() {
	f.T.Helper()
	tree := f.Git("", "write-tree")
	who := "Test <fixture@example.org> 1700000000 +0000"
	body := fmt.Sprintf("tree %s\nauthor %s\ncommitter %s\n\nfixture\n", tree, who, who)
	hash := f.Git(body, "hash-object", "-t", "commit", "-w", "--stdin")
	f.Git("", "update-ref", "HEAD", hash)
}

func (f *Fixture) Write(name, data string) {
	f.T.Helper()
	path := filepath.Join(f.Dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		f.T.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		f.T.Fatal(err)
	}
}
func (f *Fixture) Remove(name string) {
	f.T.Helper()
	if err := os.Remove(filepath.Join(f.Dir, name)); err != nil {
		f.T.Fatal(err)
	}
}
func (f *Fixture) Read(name string) string {
	f.T.Helper()
	b, err := os.ReadFile(filepath.Join(f.Dir, name))
	if err != nil {
		f.T.Fatal(err)
	}
	return string(b)
}
func (f *Fixture) Stage(name, data string) {
	f.T.Helper()
	if err := f.UpdateIndex(name, model.TreeState{Exists: true, Mode: 0100644, Content: []byte(data)}); err != nil {
		f.T.Fatal(err)
	}
}
func (f *Fixture) Snap() *model.Snapshot {
	f.T.Helper()
	s, err := f.Snapshot()
	if err != nil {
		f.T.Fatal(err)
	}
	return s
}
func (f *Fixture) AssertIndex(name, data string) {
	f.T.Helper()
	hash, err := f.IndexHash(name)
	if err != nil || hash != f.BlobHash([]byte(data)) {
		f.T.Fatalf("%q index %s expected %s, %v", name, hash, f.BlobHash([]byte(data)), err)
	}
}
