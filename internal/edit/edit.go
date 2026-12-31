// Package edit computes exact byte-coordinate changes. No decoding or newline
// normalization takes place, including when a selection is applied.
package edit

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	"github.com/0xauditx/diffslate/internal/model"
)

// split finds an overlap of the forward and reverse Myers frontiers. The
// vectors are discarded before recursing, keeping auxiliary space linear.
func split[T comparable](a, b []T) (int, int) {
	n, m := len(a), len(b)
	delta := n - m
	limit := (n + m + 1) / 2
	offset := limit + 1
	f, r := make([]int, 2*limit+3), make([]int, 2*limit+3)
	for i := range f {
		f[i] = -1
		r[i] = -1
	}
	f[offset+1] = 0
	r[offset+1] = 0
	for d := 0; d <= limit; d++ {
		for pass := 0; pass < 2; pass++ {
			v, w := f, r
			if pass == 1 {
				v, w = r, f
			}
			for k := -d; k <= d; k += 2 {
				i := offset + k
				x := v[i-1] + 1
				if k == -d || (k != d && v[i-1] < v[i+1]) {
					x = v[i+1]
				}
				y := x - k
				for x < n && y < m {
					if pass == 0 && a[x] != b[y] || pass == 1 && a[n-1-x] != b[m-1-y] {
						break
					}
					x++
					y++
				}
				v[i] = x
				j := offset + delta - k
				if (delta&1) == 1-pass && j >= 0 && j < len(w) && w[j] >= 0 && x+w[j] >= n {
					if pass == 0 {
						return x, y
					}
					return n - x, m - y
				}
			}
		}
	}
	panic("unreachable Myers frontier")
}

// Disjoint alphabets have no common subsequence. Avoid a quadratic
// frontier walk for large completely replaced runs.
func shareByte(a, b []byte) bool {
	var seen [256]bool
	for _, x := range a {
		seen[x] = true
	}
	for _, x := range b {
		if seen[x] {
			return true
		}
	}
	return false
}

func Diff(base, target []byte) []model.Edit {
	return diff(base, target, shareByte, func(i, j, u, v int) (int, int, int, int) { return i, j, u, v }, base, target)
}

// DiffLines interns complete lines, including their terminators. Offsets map
// the Myers frontier back to the original bytes without re-encoding text.
func DiffLines(base, target []byte) []model.Edit {
	ids := map[string]int{}
	lines := func(data []byte) ([]int, []int) {
		var seq []int
		offsets := []int{0}
		for line := range bytes.SplitAfterSeq(data, []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			id, ok := ids[string(line)]
			if !ok {
				id = len(ids)
				ids[string(line)] = id
			}
			seq = append(seq, id)
			offsets = append(offsets, offsets[len(offsets)-1]+len(line))
		}
		return seq, offsets
	}
	a, old := lines(base)
	b, next := lines(target)
	shared := func(x, y []int) bool {
		seen := make(map[int]bool, len(x))
		for _, i := range x {
			seen[i] = true
		}
		for _, i := range y {
			if seen[i] {
				return true
			}
		}
		return false
	}
	return diff(a, b, shared, func(i, j, u, v int) (int, int, int, int) { return old[i], old[j], next[u], next[v] }, base, target)
}

func diff[T comparable](base, target []T, shared func([]T, []T) bool, offsets func(int, int, int, int) (int, int, int, int), old, newBytes []byte) []model.Edit {
	var out []model.Edit
	var visit func(int, int, int, int)
	visit = func(i, j, u, v int) {
		for i < j && u < v && base[i] == target[u] {
			i++
			u++
		}
		for i < j && u < v && base[j-1] == target[v-1] {
			j--
			v--
		}
		if i == j && u == v {
			return
		}
		if i < j && u < v && shared(base[i:j], target[u:v]) {
			x, y := split(base[i:j], target[u:v])
			if (x != 0 || y != 0) && (i+x != j || u+y != v) {
				visit(i, i+x, u, u+y)
				visit(i+x, j, u+y, v)
				return
			}
		}
		i, j, u, v = offsets(i, j, u, v)
		if l := len(out); l > 0 && out[l-1].OldRange.End == i && out[l-1].NewRange.End == u {
			i = out[l-1].OldRange.Start
			u = out[l-1].NewRange.Start
			out = out[:l-1]
		}
		out = append(out, model.Edit{OldRange: model.ByteRange{Start: i, End: j}, NewRange: model.ByteRange{Start: u, End: v}, OldBytes: bytes.Clone(old[i:j]), NewBytes: bytes.Clone(newBytes[u:v])})
	}
	visit(0, len(base), 0, len(target))
	return out
}

func valid(edits []model.Edit) error {
	o, n := 0, 0
	for i, e := range edits {
		a, b := e.OldRange, e.NewRange
		if a.Start < o || b.Start < n || a.End < a.Start || b.End < b.Start || a.End-a.Start != len(e.OldBytes) || b.End-b.Start != len(e.NewBytes) {
			return fmt.Errorf("invalid or overlapping edit %d", i)
		}
		o, n = a.End, b.End
	}
	return nil
}

func Apply(base []byte, edits []model.Edit) ([]byte, error) {
	if err := valid(edits); err != nil {
		return nil, err
	}
	var out []byte
	pos := 0
	for i, e := range edits {
		a := e.OldRange
		if a.End > len(base) || !bytes.Equal(base[a.Start:a.End], e.OldBytes) {
			return nil, fmt.Errorf("base mismatch at edit %d", i)
		}
		out = append(out, base[pos:a.Start]...)
		out = append(out, e.NewBytes...)
		pos = a.End
	}
	return append(out, base[pos:]...), nil
}

func Equal(a, b model.Edit) bool {
	return a.OldRange == b.OldRange && a.NewRange == b.NewRange && bytes.Equal(a.OldBytes, b.OldBytes) && bytes.Equal(a.NewBytes, b.NewBytes)
}

// Project validates both coordinate systems against the full change before
// computing a selection. selected must be an ordered subset of all.
func Project(base, target []byte, all, selected []model.Edit, op model.ActionOp) ([]byte, error) {
	if op != model.Stage && op != model.Drop {
		return nil, errors.New("unknown action")
	}
	complete, err := Apply(base, all)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(complete, target) {
		return nil, errors.New("incomplete diff")
	}
	var keep []model.Edit
	s, delta := 0, 0
	for _, e := range all {
		if e.NewRange.Start != e.OldRange.Start+delta {
			return nil, errors.New("target coordinate mismatch")
		}
		delta += len(e.NewBytes) - len(e.OldBytes)
		match := s < len(selected) && Equal(e, selected[s])
		if match {
			s++
		}
		if match == (op == model.Stage) {
			keep = append(keep, e)
		}
	}
	if s != len(selected) {
		return nil, errors.New("selection is not a subset")
	}
	return Apply(base, keep)
}

func VerifyUnselectedPreserved(base, target, result []byte, all, selected []model.Edit, op model.ActionOp) error {
	want, err := Project(base, target, all, selected, op)
	if err != nil {
		return err
	}
	if !bytes.Equal(want, result) {
		return errors.New("result differs from exact projection")
	}
	return nil
}

// BuildAtoms takes zero-based edit indices. Overlapping constraints are
// transitively closed and groups retain first occurrence order.
func BuildAtoms(edits []model.Edit, constraints [][]int) ([]model.Atom, error) {
	if err := valid(edits); err != nil {
		return nil, err
	}
	parent := make([]int, len(edits))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for i != parent[i] {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for _, g := range constraints {
		for _, i := range g {
			if i < 0 || i >= len(parent) {
				return nil, fmt.Errorf("invalid edit index %d", i)
			}
			parent[find(i)] = find(g[0])
		}
	}
	var result []model.Atom
	groups := map[int]int{}
	for i, e := range edits {
		p := find(i)
		j, ok := groups[p]
		if !ok {
			j = len(result)
			groups[p] = j
			result = append(result, model.Atom{})
		}
		e.OldBytes = slices.Clone(e.OldBytes)
		e.NewBytes = slices.Clone(e.NewBytes)
		result[j].Edits = append(result[j].Edits, e)
	}
	return result, nil
}
