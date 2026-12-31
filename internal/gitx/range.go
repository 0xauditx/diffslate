package gitx

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/0xauditx/diffslate/internal/model"
)

// RevRangeSnapshot accepts a pair of revisions (direct comparison), or a
// complete A..B / A...B expression as baseRef with an empty headRef.
func (r *Repo) RevRangeSnapshot(baseRef, headRef string) (*model.Snapshot, error) {
	merge := false
	if headRef == "" {
		var ok bool
		baseRef, headRef, ok = strings.Cut(baseRef, "..")
		if !ok {
			return nil, errors.New("expected A..B or A...B")
		}
		headRef, merge = strings.CutPrefix(headRef, ".")
	} else {
		baseRef, merge = strings.CutSuffix(baseRef, "...")
	}
	resolve := func(ref string) (string, error) {
		if ref == "" || strings.HasPrefix(ref, "-") || strings.Contains(ref, "..") {
			return "", errors.New("invalid revision")
		}
		return r.line("rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	}
	base, err := resolve(baseRef)
	if err != nil {
		return nil, err
	}
	head, err := resolve(headRef)
	if err != nil {
		return nil, err
	}
	if merge {
		base, err = r.line("merge-base", base, head)
		if err != nil {
			return nil, err
		}
	}
	states := map[string]*model.FileState{}
	get := func(name string) *model.FileState {
		if states[name] == nil {
			states[name] = &model.FileState{Path: name}
		}
		return states[name]
	}
	if err = r.tree(base, func(p string, t model.TreeState) { get(p).Head = t }); err != nil {
		return nil, err
	}
	// Use the two slots read by blobs, then project them onto three trees.
	if err = r.tree(head, func(p string, t model.TreeState) { get(p).Index = t }); err != nil {
		return nil, err
	}
	s := &model.Snapshot{Head: base, RangeHead: head, ReadOnly: true}
	for _, path := range slices.Sorted(maps.Keys(states)) {
		s.Files = append(s.Files, *states[path])
	}
	if err = r.blobs(s.Files); err != nil {
		return nil, err
	}
	for i := range s.Files {
		f := &s.Files[i]
		f.Worktree, f.Index = f.Index, f.Head
		classify(f)
	}
	return s, nil
}

func RevRangeSnapshot(baseRef, headRef string) (*model.Snapshot, error) {
	r, err := Open(".")
	if err != nil {
		return nil, err
	}
	return r.RevRangeSnapshot(baseRef, headRef)
}

// IndexView isolates the candidate commit from all worktree-only edits.
func IndexView(s *model.Snapshot) *model.Snapshot {
	out := &model.Snapshot{Head: s.Head, ReadOnly: true}
	for _, src := range s.Files {
		if !src.Head.Exists && !src.Index.Exists && !src.Conflicted {
			continue
		}
		f := model.FileState{Path: src.Path, Head: src.Head, Index: src.Index, Worktree: src.Index, Conflicted: src.Conflicted}
		classify(&f)
		out.Files = append(out.Files, f)
	}
	return out
}
