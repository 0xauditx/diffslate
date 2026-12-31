package gitx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/0xauditx/diffslate/internal/model"
)

func (r *Repo) head() (string, error) {
	h, err := r.line("rev-parse", "--verify", "--quiet", "HEAD")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		ref, e := r.line("symbolic-ref", "HEAD")
		if e != nil {
			return "", e
		}
		_, e = r.line("show-ref", "--exists", ref)
		if errors.As(e, &exit) && exit.ExitCode() == 2 {
			return "", nil
		}
	}
	return h, err
}

func entry(mode, hash string) (model.TreeState, error) {
	m, err := strconv.ParseUint(mode, 8, 32)
	t := model.TreeState{Exists: true, Mode: uint32(m), BlobHash: hash}
	switch m {
	case 0100644, 0100755:
		t.Kind = model.Regular
	case 0120000:
		t.Kind = model.Symlink
	case 0160000:
		t.Kind = model.Submodule
	default:
		return t, fmt.Errorf("unsupported Git mode %q", mode)
	}
	return t, err
}

func content(t *model.TreeState, b []byte) {
	t.Content = b
	t.SHA256 = model.Hash(b)
	t.Binary = bytes.IndexByte(b, 0) >= 0
}

func (r *Repo) blobs(files []model.FileState) error {
	var list []*model.TreeState
	var input bytes.Buffer
	for i := range files {
		f := &files[i]
		for _, t := range []*model.TreeState{&f.Head, &f.Index} {
			if t.Exists && t.Kind != model.Submodule {
				list = append(list, t)
				fmt.Fprintln(&input, t.BlobHash)
			}
		}
	}
	if len(list) == 0 {
		return nil
	}
	out, err := r.run(input.Bytes(), "cat-file", "--batch")
	if err != nil {
		return err
	}
	rd := bufio.NewReader(bytes.NewReader(out))
	for _, t := range list {
		header, err := rd.ReadString('\n')
		if err != nil {
			return err
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[0] != t.BlobHash || fields[1] != "blob" {
			return fmt.Errorf("missing or invalid blob %s", t.BlobHash)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(out) {
			return errors.New("invalid blob length")
		}
		data := make([]byte, size)
		if _, err = io.ReadFull(rd, data); err != nil {
			return err
		}
		if end, err := rd.ReadByte(); err != nil || end != '\n' || r.BlobHash(data) != t.BlobHash {
			return fmt.Errorf("invalid blob %s", t.BlobHash)
		}
		content(t, data)
	}
	return nil
}

func (r *Repo) worktree(f *model.FileState) error {
	path, err := r.Path(f.Path)
	if err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	t := &f.Worktree
	t.Exists = true
	var data []byte
	switch {
	case st.Mode().IsRegular():
		t.Kind = model.Regular
		t.Mode = 0100644
		if st.Mode()&0100 != 0 {
			t.Mode = 0100755
		}
		data, err = os.ReadFile(path)
	case st.Mode()&os.ModeSymlink != 0:
		t.Kind = model.Symlink
		t.Mode = 0120000
		var link string
		link, err = os.Readlink(path)
		data = []byte(link)
	case st.IsDir() && (f.Index.Kind == model.Submodule || f.Head.Kind == model.Submodule):
		t.Kind = model.Submodule
		t.Mode = 0160000
		// An unpopulated submodule has no worktree commit.
		if _, err = os.Lstat(path + "/.git"); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		sub := Repo{root: path}
		t.BlobHash, err = sub.head()
		return err
	default:
		t.Kind = model.Special
		f.Unsupported = true
		return nil
	}
	if err != nil {
		return err
	}
	t.BlobHash = r.BlobHash(data)
	content(t, data)
	return nil
}

func classify(f *model.FileState) {
	h, i, w := f.Head, f.Index, f.Worktree
	f.Staged = !h.Equal(i)
	f.Untracked = !i.Exists && w.Exists && !f.Conflicted
	f.Unstaged = !i.Equal(w) && (!f.Untracked || h.Exists)
	f.Deleted = h.Exists && !i.Exists || i.Exists && !w.Exists
	f.ModeChanged = h.Exists && i.Exists && h.Mode != i.Mode || i.Exists && w.Exists && i.Mode != w.Mode
	for _, t := range []model.TreeState{h, i, w} {
		f.Binary = f.Binary || t.Binary
		f.Symlink = f.Symlink || t.Kind == model.Symlink
		f.Submodule = f.Submodule || t.Kind == model.Submodule
	}
	switch {
	case !f.Staged && !f.Unstaged && !f.Untracked && !f.Conflicted:
		f.Status = model.Unchanged
	case f.Conflicted:
		f.Status = model.Conflicted
	case f.Renamed:
		f.Status = model.Renamed
	case f.Copied:
		f.Status = model.Copied
	case f.Symlink:
		f.Status = model.StatusSymlink
	case f.Submodule:
		f.Status = model.StatusSubmodule
	case f.Binary:
		f.Status = model.Binary
	case f.ModeChanged:
		f.Status = model.ModeChanged
	case f.Staged && f.Unstaged:
		f.Status = model.Mixed
	case f.Deleted:
		f.Status = model.Deleted
	case f.Untracked:
		f.Status = model.Untracked
	case f.Staged:
		f.Status = model.Staged
	case f.Unstaged:
		f.Status = model.Unstaged
	default:
		f.Status = model.Unchanged
	}
}

// Git has no stored rename metadata. For unstaged additions, compare the
// same bounded line spans as Git's similarity heuristic (50% common bytes).
func similarity(a, b []byte) int {
	if bytes.Equal(a, b) {
		return 100
	}
	size := max(len(a), len(b))
	if min(len(a), len(b))*2 < size {
		return 0
	}
	spans := func(data []byte) map[string]int {
		counts := map[string]int{}
		for len(data) > 0 {
			n := min(64, len(data))
			if i := bytes.IndexByte(data[:n], '\n'); i >= 0 {
				n = i + 1
			}
			counts[string(data[:n])] += n
			data = data[n:]
		}
		return counts
	}
	left := spans(a)
	common := 0
	for k, n := range spans(b) {
		common += min(n, left[k])
	}
	return common * 100 / size
}

// Only the cached comparison can use Git rename detection without handing
// worktree bytes to Git's conversion machinery.
func (r *Repo) cachedMoves(head string, files map[string]*model.FileState) error {
	out, err := r.run(nil, "diff-index", "--cached", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "-M", "-C", "--find-copies-harder", "--diff-filter=RC", "--name-status", "-z", head, "--")
	if err != nil {
		return err
	}
	fields := records(out)
	if len(fields)%3 != 0 {
		return errors.New("invalid rename output")
	}
	for i := 0; i < len(fields); i += 3 {
		src, dst := files[fields[i+1]], files[fields[i+2]]
		if src == nil || dst == nil {
			return errors.New("index changed while detecting renames")
		}
		dst.SourcePath = src.Path
		if strings.HasPrefix(fields[i], "R") {
			dst.Renamed = true
			src.Renamed = true
		} else {
			dst.Copied = true
		}
	}
	return nil
}

func worktreeMoves(files []model.FileState) {
	for i := range files {
		dst := &files[i]
		if dst.Index.Exists || dst.Worktree.Kind != model.Regular || dst.Conflicted {
			continue
		}
		best := 49
		var source *model.FileState
		for j := range files {
			src := &files[j]
			if src.Worktree.Exists || src.Index.Kind != model.Regular || src.Conflicted {
				continue
			}
			score := similarity(src.Index.Content, dst.Worktree.Content)
			if score > best {
				best, source = score, src
			}
		}
		if source != nil {
			dst.SourcePath = source.Path
			dst.Renamed = true
			source.Renamed = true
		}
	}
}

// Snapshot includes tracked and non-ignored untracked paths. Explicit paths
// are also inspected when missing or newly ignored during undo/recovery.
func (r *Repo) Snapshot(include ...string) (*model.Snapshot, error) {
	head, err := r.head()
	if err != nil {
		return nil, err
	}
	byPath := map[string]*model.FileState{}
	get := func(path string) *model.FileState {
		if byPath[path] == nil {
			byPath[path] = &model.FileState{Path: path}
		}
		return byPath[path]
	}
	if head != "" {
		if err := r.tree(head, func(path string, t model.TreeState) { get(path).Head = t }); err != nil {
			return nil, err
		}
	}
	data, err := r.run(nil, "ls-files", "--stage", "-v", "-z")
	if err != nil {
		return nil, err
	}
	for _, rec := range records(data) {
		meta, name, ok := strings.Cut(rec, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 {
			return nil, errors.New("invalid index entry")
		}
		f := get(name)
		if fields[3] != "0" {
			f.Conflicted = true
			continue
		}
		f.Unsupported = fields[0] != "H"
		f.Index, err = entry(fields[1], fields[2])
		if err != nil {
			return nil, err
		}
	}
	if head != "" {
		if err = r.cachedMoves(head, byPath); err != nil {
			return nil, err
		}
	}
	other, err := r.run(nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, name := range records(other) {
		if !strings.HasSuffix(name, "/") {
			get(name)
		}
	}
	for _, name := range include {
		get(name)
	}
	names := make([]string, 0, len(byPath))
	for name := range byPath {
		names = append(names, name)
	}
	slices.Sort(names)
	s := &model.Snapshot{Head: head}
	if len(names) == 0 {
		return s, nil
	}
	input := []byte(strings.Join(names, "\x00") + "\x00")
	sources := [][]string{nil, {"--cached"}}
	if head != "" {
		sources = append(sources, []string{"--source=" + head})
	}
	for _, src := range sources {
		args := append([]string{"check-attr", "-z", "--stdin"}, src...)
		attrs, err := r.run(input, append(args, "filter", "diff")...)
		if err != nil {
			return nil, err
		}
		fields := records(attrs)
		if len(fields) != len(names)*6 {
			return nil, errors.New("invalid attribute output")
		}
		for j, name := range names {
			attrs := fields[6*j : 6*j+6]
			if attrs[0] != name || attrs[1] != "filter" || attrs[3] != name || attrs[4] != "diff" {
				return nil, errors.New("attribute path mismatch")
			}
			// The built-in binary macro sets -diff, even for NUL-free bytes.
			if attrs[5] == "unset" {
				byPath[name].Binary = true
			}
			value := attrs[2]
			if value != "unspecified" && value != "unset" {
				byPath[name].HasFilter = true
			}
		}
	}
	for _, name := range names {
		f := byPath[name]
		if err = r.worktree(f); err != nil {
			return nil, fmt.Errorf("%q: %w", name, err)
		}
		s.Files = append(s.Files, *f)
	}
	if err = r.blobs(s.Files); err != nil {
		return nil, err
	}
	worktreeMoves(s.Files)
	for i := range s.Files {
		classify(&s.Files[i])
	}
	return s, nil
}

func (r *Repo) tree(head string, set func(string, model.TreeState)) error {
	data, err := r.run(nil, "ls-tree", "-rz", head)
	if err != nil {
		return err
	}
	for _, rec := range records(data) {
		meta, name, ok := strings.Cut(rec, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return errors.New("invalid ls-tree entry")
		}
		state, err := entry(fields[0], fields[2])
		if err != nil {
			return err
		}
		set(name, state)
	}
	return nil
}
