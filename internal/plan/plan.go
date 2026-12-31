// Package plan builds content-addressed, immutable analysis records.
package plan

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/0xauditx/diffslate/internal/analyze/golang"
	"github.com/0xauditx/diffslate/internal/cluster"
	"github.com/0xauditx/diffslate/internal/edit"
	"github.com/0xauditx/diffslate/internal/gitx"
	"github.com/0xauditx/diffslate/internal/model"
	"github.com/0xauditx/diffslate/internal/watch"
)

func digest(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return model.Hash(data)
}
func order(a, b model.Edit) int {
	return cmp.Or(cmp.Compare(a.OldRange.Start, b.OldRange.Start), cmp.Compare(a.NewRange.Start, b.NewRange.Start), cmp.Compare(a.OldRange.End, b.OldRange.End), cmp.Compare(a.NewRange.End, b.NewRange.End))
}

func fingerprint(s *model.Snapshot, c *model.Cluster) (string, error) {
	var atoms []string
	for i := range c.Atoms {
		a := &c.Atoms[i]
		a.Path = filepath.ToSlash(filepath.Clean(a.Path))
		f := s.File(a.Path)
		if f == nil || len(a.Edits) == 0 {
			return "", fmt.Errorf("%q: missing file or empty atom", a.Path)
		}
		slices.SortFunc(a.Edits, order)
		var changes []string
		for _, e := range a.Edits {
			changes = append(changes, digest([]any{e.OldRange, e.NewRange, model.Hash(e.OldBytes), model.Hash(e.NewBytes)}))
		}
		atoms = append(atoms, digest([]any{a.Path, f.Status, f.Head.BlobHash, f.Index.BlobHash, f.Worktree.SHA256, changes}))
	}
	if len(atoms) == 0 {
		return "", errors.New("empty cluster")
	}
	slices.Sort(atoms)
	slices.SortFunc(c.Atoms, func(a, b model.Atom) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(digest(a.Edits), digest(b.Edits)))
	})
	return digest(atoms), nil
}

func operationID(id, fingerprint string) string { return model.Hash([]byte(id + "/" + fingerprint)) }
func prefixes(full []string) ([]string, error) {
	ids := make([]string, len(full))
	sorted := slices.Clone(full)
	slices.Sort(sorted)
	for i, h := range full {
		j, _ := slices.BinarySearch(sorted, h)
		n := 6
		for _, k := range []int{j - 1, j + 1} {
			if k < 0 || k >= len(sorted) {
				continue
			}
			for n <= len(h) && strings.HasPrefix(sorted[k], h[:n]) {
				n++
			}
			if n > len(h) {
				return nil, errors.New("duplicate cluster identity")
			}
		}
		ids[i] = h[:n]
	}
	return ids, nil
}

// New freezes the input by value. Equivalent snapshots and cluster sets
// produce identical IDs. Supplied IDs are always recomputed.
func New(snapshot *model.Snapshot, report model.Report, readOnly bool) (*model.PlanSnapshot, error) {
	if snapshot == nil {
		return nil, errors.New("missing snapshot")
	}
	for _, f := range snapshot.Files {
		if !utf8.ValidString(f.Path) || !filepath.IsLocal(f.Path) || filepath.Clean(f.Path) != f.Path || f.Path == "." {
			return nil, fmt.Errorf("unsafe path %q", f.Path)
		}
	}
	for _, c := range allGroups(report) {
		for _, a := range c.Atoms {
			if !utf8.ValidString(a.Path) || slices.Contains(strings.Split(a.Path, "/"), "..") {
				return nil, fmt.Errorf("unsafe atom path %q", a.Path)
			}
		}
	}
	p := model.Clone(model.PlanSnapshot{Snapshot: *snapshot, Report: report, ReadOnly: readOnly || snapshot.ReadOnly || snapshot.RangeHead != ""})
	slices.SortFunc(p.Snapshot.Files, func(a, b model.FileState) int { return strings.Compare(a.Path, b.Path) })
	for i, f := range p.Snapshot.Files {
		if i > 0 && f.Path == p.Snapshot.Files[i-1].Path {
			return nil, fmt.Errorf("duplicate path %q", f.Path)
		}
	}
	for _, cs := range [][]model.Cluster{p.Report.Clusters, p.Report.FoldedFormatting} {
		for i := range cs {
			fp, err := fingerprint(&p.Snapshot, &cs[i])
			if err != nil {
				return nil, err
			}
			cs[i].ID = ""
			cs[i].Fingerprint = fp
		}
		slices.SortFunc(cs, func(a, b model.Cluster) int {
			return cmp.Or(strings.Compare(a.Atoms[0].Path, b.Atoms[0].Path), strings.Compare(a.Fingerprint, b.Fingerprint))
		})
	}
	p.ID = digest(p)
	var full []string
	cs := allGroups(p.Report)
	for _, c := range cs {
		full = append(full, operationID(p.ID, c.Fingerprint))
	}
	ids, err := prefixes(full)
	if err != nil {
		return nil, err
	}
	for i := range cs {
		cs[i].ID = ids[i]
	}
	copy(p.Report.Clusters, cs)
	copy(p.Report.FoldedFormatting, cs[len(p.Report.Clusters):])
	return &p, nil
}

func allGroups(r model.Report) []model.Cluster { return slices.Concat(r.Clusters, r.FoldedFormatting) }

func Analyze(s *model.Snapshot) (*model.PlanSnapshot, error) { return AnalyzeFocus(s, "") }

func AnalyzeFocus(s *model.Snapshot, focus string) (*model.PlanSnapshot, error) {
	if s == nil {
		return nil, errors.New("missing snapshot")
	}
	var report model.Report
	edits := map[string][]model.Edit{}
	for _, f := range s.Files {
		if f.Status == model.Unchanged {
			continue
		}
		if f.Staged {
			report.Summary.Staged++
		}
		if f.Unstaged {
			report.Summary.Unstaged++
		}
		if f.Unstaged && f.Staged {
			report.Summary.Mixed++
		}
		if f.Untracked {
			report.Summary.Untracked++
		}
		var changes []model.Edit
		if !f.Binary {
			changes = edit.DiffLines(f.Head.Content, f.Worktree.Content)
		}
		if len(changes) == 0 {
			changes = []model.Edit{{}}
		}
		edits[f.Path] = changes
	}
	before, after, err := golang.Bind(s)
	if err != nil {
		return nil, err
	}
	report.Watch = watch.Analyze(s, edits, before, after)
	if err = cluster.Build(s, edits, before, after, focus, &report); err != nil {
		return nil, err
	}
	for _, list := range [][]model.Cluster{report.Clusters, report.FoldedFormatting} {
		for i := range list {
			c := &list[i]
			c.CanStage, c.CanDrop = !s.ReadOnly, !s.ReadOnly
			for _, atom := range c.Atoms {
				name := atom.Path
				f := s.File(name)
				reason := ""
				switch {
				case s.ReadOnly:
					reason = "read-only"
				case atom.SharedImport:
					reason = sharedReason(name)
				default:
					if err := CheckFile(*f, f, model.Stage); err != nil {
						reason = err.Error()
					} else if f.Untracked {
						c.CanDrop = false
						const restriction = "untracked file: stage whole file only (drop disabled)"
						if !slices.Contains(c.Restrictions, restriction) {
							c.Restrictions = append(c.Restrictions, restriction)
						}
					}
				}
				if reason != "" {
					c.CanStage, c.CanDrop = false, false
					if !slices.Contains(c.Restrictions, reason) {
						c.Restrictions = append(c.Restrictions, reason)
					}
				}
			}
		}
	}
	return New(s, report, s.ReadOnly)
}

func sharedReason(name string) string {
	return fmt.Sprintf("%q: shared import changes require selecting the import and all dependent groups together", name)
}

func validate(p *model.PlanSnapshot) error {
	if p == nil {
		return errors.New("missing plan")
	}
	rebuilt, err := New(&p.Snapshot, p.Report, p.ReadOnly)
	if err != nil {
		return err
	}
	if digest(p) != digest(rebuilt) {
		return errors.New("plan modified or invalid")
	}
	return nil
}

func Save(repo *gitx.Repo, p *model.PlanSnapshot) error {
	if err := validate(p); err != nil {
		return err
	}
	dir := filepath.Join(repo.PrivateDir(), "plans")
	for _, d := range []string{repo.PrivateDir(), dir} {
		if err := gitx.PrivateDirectory(d); err != nil {
			return err
		}
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, p.ID+".json")
	err = gitx.WriteAtomic(path, data, 0600, true)
	if errors.Is(err, os.ErrExist) {
		old, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if bytes.Equal(old, data) {
			return nil
		}
	}
	return err
}

func Load(repo *gitx.Repo, id string) (*model.PlanSnapshot, error) {
	if _, err := hex.DecodeString(id); err != nil || len(id) != 64 {
		return nil, errors.New("invalid plan ID")
	}
	data, err := os.ReadFile(filepath.Join(repo.PrivateDir(), "plans", id+".json"))
	if err != nil {
		return nil, err
	}
	var p model.PlanSnapshot
	if err = json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	if p.ID != id {
		return nil, errors.New("plan ID mismatch")
	}
	if err = validate(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

// Resolve searches every saved plan unless scoped to one full plan ID.
// Stale plans participate in ambiguity checks before any live-state check.
func Resolve(repo *gitx.Repo, planID, prefix string) (*model.PlanSnapshot, string, error) {
	if len(prefix) < 6 {
		return nil, "", errors.New("operation ID requires at least six digits")
	}
	var ids []string
	if planID != "" {
		ids = []string{planID}
	} else {
		entries, err := os.ReadDir(filepath.Join(repo.PrivateDir(), "plans"))
		if err != nil {
			return nil, "", err
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") {
				ids = append(ids, strings.TrimSuffix(e.Name(), ".json"))
			}
		}
	}
	var found *model.PlanSnapshot
	var id string
	for _, pid := range ids {
		p, err := Load(repo, pid)
		if err != nil {
			return nil, "", err
		}
		for _, c := range allGroups(p.Report) {
			if strings.HasPrefix(operationID(p.ID, c.Fingerprint), prefix) {
				if found != nil {
					return nil, "", errors.New("ambiguous operation, provide longer prefix or explicit plan ID")
				}
				found, id = p, c.ID
			}
		}
	}
	if found == nil {
		return nil, "", errors.New("unknown operation ID")
	}
	return found, id, nil
}
