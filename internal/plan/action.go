package plan

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/0xauditx/diffslate/internal/analyze/golang"
	"github.com/0xauditx/diffslate/internal/edit"
	"github.com/0xauditx/diffslate/internal/model"
)

// CheckFile is also used at the transaction boundary, after taking the lock.
func CheckFile(before model.FileState, live *model.FileState, op model.ActionOp) error {
	name := before.Path
	if live == nil || name != live.Path || !before.Head.Equal(live.Head) || !before.Index.Equal(live.Index) || !before.Worktree.Equal(live.Worktree) {
		return fmt.Errorf("%q: snapshot drift, re-analyze", name)
	}
	for _, f := range []model.FileState{before, *live} {
		reason := ""
		switch {
		case f.Conflicted:
			reason = "conflict"
		case f.Renamed || f.Copied:
			reason = "rename/copy"
		case f.HasFilter:
			reason = "Git filter"
		case f.Symlink || f.Submodule || f.Unsupported:
			reason = "unsupported file kind or index flags"
		case f.Binary:
			reason = "binary"
		case f.ModeChanged:
			reason = "mode change"
		case !f.Head.Equal(f.Index):
			reason = "staged-only"
			if !f.Index.Equal(f.Worktree) {
				reason = "mixed staged and unstaged changes"
			}
		case f.Index.Equal(f.Worktree):
			reason = "no worktree change"
		case !f.Index.Exists && op != model.Stage:
			reason = "untracked drop"
		}
		if reason != "" {
			return fmt.Errorf("%q: refused %s", name, reason)
		}
		for _, t := range []model.TreeState{f.Head, f.Index, f.Worktree} {
			if t.Exists && (t.Kind != model.Regular || t.Binary || t.SHA256 != model.Hash(t.Content)) {
				return fmt.Errorf("%q: invalid text state", name)
			}
		}
	}
	return nil
}

type choice struct {
	e       model.Edit
	include bool
}

func project(f model.FileState, choices []choice, op model.ActionOp) (model.ActionFileOp, error) {
	var out model.ActionFileOp
	slices.SortFunc(choices, func(a, b choice) int { return order(a.e, b.e) })
	var all, sel []model.Edit
	for i, c := range choices {
		if i > 0 && edit.Equal(c.e, choices[i-1].e) {
			if c.include != choices[i-1].include {
				return out, errors.New("selection cuts a shared atom")
			}
			continue
		}
		all = append(all, c.e)
		if c.include {
			sel = append(sel, c.e)
		}
	}
	if (!f.Index.Exists || !f.Worktree.Exists) && len(all) != len(sel) {
		return out, errors.New("creation or deletion requires whole-file selection")
	}
	target, err := edit.Project(f.Index.Content, f.Worktree.Content, all, sel, op)
	if err != nil {
		return out, err
	}
	if err = edit.VerifyUnselectedPreserved(f.Index.Content, f.Worktree.Content, target, all, sel, op); err != nil {
		return out, err
	}
	before, after := f.Index, f.Worktree
	if op == model.Drop {
		before, after = after, before
	}
	out = model.ActionFileOp{Path: f.Path, Before: model.Clone(f), TargetBytes: target, TargetExists: after.Exists, TargetMode: after.Mode, ExpectedBeforeHash: before.SHA256}
	if after.Exists {
		out.ExpectedAfterHash = model.Hash(target)
	}
	return out, nil
}

func BuildActionPlan(p *model.PlanSnapshot, op model.ActionOp, targetIDs []string, live *model.Snapshot) (*model.ActionPlan, error) {
	if err := validate(p); err != nil {
		return nil, err
	}
	if p.ReadOnly || live != nil && live.ReadOnly {
		return nil, errors.New("rev-range plan is read-only")
	}
	if live == nil || len(targetIDs) == 0 || op != model.Stage && op != model.Drop {
		return nil, errors.New("invalid action or empty selection")
	}
	groups := allGroups(p.Report)
	chosen := map[string]bool{}
	paths := map[string]bool{}
	shared := map[string]bool{}
	for _, id := range targetIDs {
		var hit *model.Cluster
		for i, c := range groups {
			if len(id) >= 6 && strings.HasPrefix(operationID(p.ID, c.Fingerprint), id) {
				if hit != nil {
					return nil, fmt.Errorf("ambiguous ID %q, use longer prefix", id)
				}
				hit = &groups[i]
			}
		}
		if hit == nil {
			return nil, fmt.Errorf("unknown operation ID %q for plan", id)
		}
		chosen[hit.ID] = true
		for _, a := range hit.Atoms {
			paths[a.Path] = true
			if a.SharedImport {
				shared[a.Path] = true
			}
		}
	}
	byPath := map[string][]choice{}
	for _, c := range groups {
		for _, a := range c.Atoms {
			if paths[a.Path] {
				if !chosen[c.ID] && a.SharedImport && shared[a.Path] {
					return nil, errors.New(sharedReason(a.Path))
				}
				for _, e := range a.Edits {
					byPath[a.Path] = append(byPath[a.Path], choice{e, chosen[c.ID]})
				}
			}
		}
	}
	names := make([]string, 0, len(paths))
	for path := range paths {
		names = append(names, path)
	}
	slices.Sort(names)
	act := &model.ActionPlan{Op: op, PlanID: p.ID, Head: p.Snapshot.Head}
	for _, name := range names {
		f := p.Snapshot.File(name)
		if live.Head != p.Snapshot.Head {
			return nil, fmt.Errorf("%q: HEAD drift, re-analyze", name)
		}
		if err := CheckFile(*f, live.File(name), op); err != nil {
			return nil, err
		}
		file, err := project(*f, byPath[name], op)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", name, err)
		}
		act.Files = append(act.Files, file)
	}
	if err := golang.ValidatePartial(live, act); err != nil {
		return nil, err
	}
	act.Integrity = actionDigest(*act)
	return act, nil
}

// DryRun may change after preview. All write parameters are bound to the
// original projection, including path membership for multi-file selections.
func actionDigest(a model.ActionPlan) string {
	a.Integrity = ""
	a.DryRun = false
	return digest(a)
}

func ValidateAction(a model.ActionPlan) error {
	if a.Integrity != actionDigest(a) {
		return errors.New("action plan modified after projection")
	}
	return nil
}
