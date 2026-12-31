// Package gitx accesses local Git objects without invoking content conversion.
package gitx

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/0xauditx/diffslate/internal/model"
)

type Repo struct {
	root, private string
	sha256        bool
}

func (r *Repo) Root() string       { return r.root }
func (r *Repo) PrivateDir() string { return r.private }

func (r *Repo) run(input []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	flags := []string{"--no-pager", "--no-lazy-fetch", "--no-replace-objects", "--literal-pathspecs", "-c", "core.quotepath=false", "-c", "core.fsmonitor=false", "-c", "diff.external=", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "core.fsync=loose-object,index"}
	cmd := exec.CommandContext(ctx, "git", append(flags, args...)...)
	cmd.Dir = r.root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0", "GIT_PAGER=cat", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], ctx.Err())
	}
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (r *Repo) line(args ...string) (string, error) {
	b, err := r.run(nil, args...)
	return strings.TrimSuffix(string(b), "\n"), err
}
func Open(dir string) (*Repo, error) {
	r := &Repo{root: dir}
	root, err := r.line("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	r.root = root
	p, err := r.line("rev-parse", "--git-path", "diffslate")
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	r.private = p
	format, err := r.line("rev-parse", "--show-object-format")
	if err != nil {
		return nil, err
	}
	if format != "sha1" && format != "sha256" {
		return nil, fmt.Errorf("unknown Git format %q", format)
	}
	r.sha256 = format == "sha256"
	return r, nil
}

// Path rejects aliases and symlinked ancestors, including directories that
// replaced tracked paths. The final component is inspected separately.
func (r *Repo) Path(name string) (string, error) {
	if !utf8.ValidString(name) || !filepath.IsLocal(name) || filepath.Clean(name) != name || name == "." || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("unsafe path %q", name)
	}
	parts := strings.Split(name, "/")
	path := r.root
	for i, part := range parts {
		if strings.EqualFold(part, ".git") {
			return "", fmt.Errorf("reserved path %q", name)
		}
		path = filepath.Join(path, part)
		if i < len(parts)-1 {
			st, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			if !st.IsDir() {
				return "", fmt.Errorf("%q: unsafe parent", name)
			}
		}
	}
	return path, nil
}

func (r *Repo) BlobHash(b []byte) string {
	h := sha1.New()
	if r.sha256 {
		h = sha256.New()
	}
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (r *Repo) IndexHash(name string) (string, error) {
	if _, err := r.Path(name); err != nil {
		return "", err
	}
	b, err := r.run(nil, "ls-files", "--stage", "-z", "--", name)
	if err != nil {
		return "", err
	}
	for _, line := range records(b) {
		meta, path, _ := strings.Cut(line, "\t")
		if path != name {
			continue
		}
		parts := strings.Fields(meta)
		if len(parts) != 3 || parts[2] != "0" {
			return "", fmt.Errorf("%q: conflicted index", name)
		}
		return parts[1], nil
	}
	return "", nil
}

// UpdateIndex never reads the worktree as a source of blob bytes.
func (r *Repo) UpdateIndex(name string, state model.TreeState) error {
	if _, err := r.Path(name); err != nil {
		return err
	}
	if !state.Exists {
		_, err := r.run(nil, "update-index", "--force-remove", "--", name)
		return err
	}
	if state.Mode != 0100644 && state.Mode != 0100755 {
		return fmt.Errorf("%q: unsupported mode %o", name, state.Mode)
	}
	oid, err := r.run(state.Content, "hash-object", "-w", "--stdin", "--no-filters")
	if err != nil {
		return err
	}
	hash := strings.TrimSpace(string(oid))
	if hash != r.BlobHash(state.Content) || state.BlobHash != "" && state.BlobHash != hash {
		return fmt.Errorf("%q: blob mismatch", name)
	}
	_, err = r.run(nil, "update-index", "--add", "--cacheinfo", fmt.Sprintf("%o,%s,%s", state.Mode, hash, name))
	return err
}

func records(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}
