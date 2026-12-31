package tx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/0xauditx/diffslate/internal/gitx"
	"github.com/0xauditx/diffslate/internal/model"
	"github.com/0xauditx/diffslate/internal/plan"
)

// Options is per execution so independent repositories never share hooks.
type Options struct{ FailAfterApplyFile func(count int) error }

func permission(repo *gitx.Repo, f model.FileState) (uint32, error) {
	path, err := repo.Path(f.Path)
	if err != nil {
		return 0, err
	}
	st, err := os.Lstat(path)
	if !f.Worktree.Exists && errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !f.Worktree.Exists || !st.Mode().IsRegular() || st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return 0, fmt.Errorf("%q: unsafe worktree file", f.Path)
	}
	return uint32(st.Mode().Perm()), nil
}
func prepare(repo *gitx.Repo, a *model.ActionPlan) ([]model.TxFile, error) {
	if a.Op != model.Stage && a.Op != model.Drop || len(a.Files) == 0 {
		return nil, errors.New("invalid action")
	}
	live, err := repo.Snapshot()
	if err != nil {
		return nil, err
	}
	var files []model.TxFile
	seen := map[string]bool{}
	for _, item := range a.Files {
		name := item.Path
		if name != item.Before.Path || seen[name] || live.Head != a.Head {
			return nil, fmt.Errorf("%q: invalid path, duplicate or HEAD drift", name)
		}
		seen[name] = true
		f := live.File(name)
		if err = plan.CheckFile(item.Before, f, a.Op); err != nil {
			return nil, err
		}
		perm, err := permission(repo, *f)
		if err != nil {
			return nil, err
		}
		before, after := f.Index, f.Worktree
		if a.Op == model.Drop {
			before, after = after, before
		}
		if after.Exists {
			after.Content = slices.Clone(item.TargetBytes)
			after.BlobHash = repo.BlobHash(after.Content)
			after.SHA256 = model.Hash(after.Content)
		}
		if before.SHA256 != item.ExpectedBeforeHash || after.SHA256 != item.ExpectedAfterHash || after.Exists != item.TargetExists || after.Mode != item.TargetMode || !after.Exists && len(item.TargetBytes) != 0 {
			return nil, fmt.Errorf("%q: inconsistent action hashes or metadata", name)
		}
		file := model.TxFile{Before: *f, Permission: perm, After: after, AfterPermission: perm}
		if a.Op == model.Drop && perm == 0 && !before.Exists {
			file.AfterPermission = after.Mode & 0777
		}
		files = append(files, file)
	}
	return files, nil
}

// Apply with DryRun validates live state without creating even the lock.
func Apply(repo *gitx.Repo, action *model.ActionPlan, options ...Options) error {
	if action == nil || len(options) > 1 {
		return errors.New("invalid transaction arguments")
	}
	a := model.Clone(*action)
	if err := plan.ValidateAction(a); err != nil {
		return err
	}
	if a.DryRun {
		_, err := prepare(repo, &a)
		return err
	}
	var opts Options
	if len(options) == 1 {
		opts = options[0]
	}
	return locked(repo, false, func(dir string, records []model.TxRecord) error {
		files, err := prepare(repo, &a)
		if err != nil {
			return err
		}
		return execute(repo, dir, &model.TxRecord{ID: nextID(records), Head: a.Head, Op: a.Op, Files: files}, opts)
	})
}

func execute(repo *gitx.Repo, dir string, t *model.TxRecord, opts Options) (err error) {
	if err = gitx.PrivateDirectory(filepath.Join(dir, t.ID)); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, ErrRecovery, save(dir, t, model.RecoveryRequired))
		}
	}()
	for _, state := range []model.TxState{model.Preparing, model.Prepared, model.Applying} {
		if err = save(dir, t, state); err != nil {
			return err
		}
	}
	for i, f := range t.Files {
		if err = check(repo, t, f, false); err != nil {
			return err
		}
		if err = write(repo, t.Op, f.Before.Path, f.After, f.AfterPermission); err != nil {
			return err
		}
		if opts.FailAfterApplyFile != nil {
			if err = opts.FailAfterApplyFile(i + 1); err != nil {
				return err
			}
		}
	}
	if err = checkAll(repo, t, true); err != nil {
		return err
	}
	return save(dir, t, model.Committed)
}

func write(repo *gitx.Repo, op model.ActionOp, name string, target model.TreeState, perm uint32) error {
	if op == model.Stage {
		return repo.UpdateIndex(name, target)
	}
	if op != model.Drop {
		return errors.New("unknown journal operation")
	}
	path, err := repo.Path(name)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if !target.Exists {
		if err = os.Remove(path); err != nil {
			return err
		}
		return gitx.SyncDir(dir)
	}
	if target.Kind != model.Regular || model.Hash(target.Content) != target.SHA256 {
		return fmt.Errorf("%q: invalid restore data", name)
	}
	if err = os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return gitx.WriteAtomic(path, target.Content, os.FileMode(perm), false)
}

func matches(op model.ActionOp, file model.TxFile, current *model.FileState, perm uint32, after bool) bool {
	i, w, p := file.Before.Index, file.Before.Worktree, file.Permission
	if after {
		if op == model.Stage {
			i = file.After
		} else {
			w = file.After
			p = file.AfterPermission
		}
	}
	return current != nil && !current.Conflicted && !current.Unsupported && current.Index.Equal(i) && current.Worktree.Equal(w) && perm == p
}

func check(repo *gitx.Repo, t *model.TxRecord, file model.TxFile, after bool) error {
	name := file.Before.Path
	live, err := repo.Snapshot(name)
	if err != nil {
		return err
	}
	if !after && t.UndoOf == "" {
		if live.Head != t.Head {
			return fmt.Errorf("%q: HEAD drift before write", name)
		}
		if err = plan.CheckFile(file.Before, live.File(name), t.Op); err != nil {
			return err
		}
	}
	return checkLive(repo, t.Op, file, live.File(name), after)
}
func checkLive(repo *gitx.Repo, op model.ActionOp, file model.TxFile, current *model.FileState, after bool) error {
	perm, err := permission(repo, *current)
	if err != nil {
		return err
	}
	if !matches(op, file, current, perm, after) {
		return fmt.Errorf("%q: external change, refusing overwrite", file.Before.Path)
	}
	return nil
}
func snapshot(repo *gitx.Repo, t *model.TxRecord) (*model.Snapshot, error) {
	names := make([]string, len(t.Files))
	for i, f := range t.Files {
		names[i] = f.Before.Path
	}
	return repo.Snapshot(names...)
}
func checkAll(repo *gitx.Repo, t *model.TxRecord, after bool) error {
	live, err := snapshot(repo, t)
	if err != nil {
		return err
	}
	for _, f := range t.Files {
		if err = checkLive(repo, t.Op, f, live.File(f.Before.Path), after); err != nil {
			return err
		}
	}
	return nil
}

func inverse(op model.ActionOp, f model.TxFile) model.TreeState {
	if op == model.Stage {
		return f.Before.Index
	}
	return f.Before.Worktree
}

// Undo journals the inverse as its own transaction. If it crashes, recovery
// restores the exact state immediately preceding the undo, including force.
func Undo(repo *gitx.Repo, force bool) error {
	return locked(repo, false, func(dir string, records []model.TxRecord) error {
		undone := map[string]bool{}
		for i := len(records) - 1; i >= 0; i-- {
			t := &records[i]
			if t.State != model.Committed {
				continue
			}
			if t.UndoOf != "" {
				undone[t.UndoOf] = true
				continue
			}
			if undone[t.ID] {
				continue
			}
			live, err := snapshot(repo, t)
			if err != nil {
				return err
			}
			undo := &model.TxRecord{ID: nextID(records), UndoOf: t.ID, Op: t.Op}
			for _, f := range t.Files {
				cur := live.File(f.Before.Path)
				perm, err := permission(repo, *cur)
				if err != nil {
					return err
				}
				if cur.Conflicted || cur.Unsupported || cur.Symlink || cur.Submodule || !force && !matches(t.Op, f, cur, perm, true) {
					return fmt.Errorf("%q: cannot undo external change", cur.Path)
				}
				afterPerm := perm
				if t.Op == model.Drop {
					afterPerm = f.Permission
				}
				undo.Files = append(undo.Files, model.TxFile{Before: *cur, Permission: perm, After: inverse(t.Op, f), AfterPermission: afterPerm})
			}
			return execute(repo, dir, undo, Options{})
		}
		return errors.New("no committed transaction to undo")
	})
}

// Recover preflights every path before restoring any. Already-restored
// entries allow repeated recovery after another interruption.
func Recover(repo *gitx.Repo) error {
	return locked(repo, true, func(dir string, records []model.TxRecord) error {
		for i := range records {
			t := &records[i]
			if t.State != model.RecoveryRequired {
				continue
			}
			live, err := snapshot(repo, t)
			if err != nil {
				return err
			}
			var pending []model.TxFile
			for _, f := range t.Files {
				cur := live.File(f.Before.Path)
				perm, err := permission(repo, *cur)
				if err != nil {
					return err
				}
				if matches(t.Op, f, cur, perm, false) {
					continue
				}
				if !matches(t.Op, f, cur, perm, true) {
					return fmt.Errorf("%q: unknown external change, recovery stopped", cur.Path)
				}
				pending = append(pending, f)
			}
			for _, f := range pending {
				if err = check(repo, t, f, true); err != nil {
					return err
				}
				if err = write(repo, t.Op, f.Before.Path, inverse(t.Op, f), f.Permission); err != nil {
					return err
				}
			}
			if err = checkAll(repo, t, false); err != nil {
				return err
			}
			if err = save(dir, t, model.Recovered); err != nil {
				return err
			}
		}
		return nil
	})
}
