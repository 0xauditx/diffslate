package edit

import (
	"bytes"
	"math/rand/v2"
	"testing"

	"github.com/0xauditx/diffslate/internal/model"
)

func TestProjection(t *testing.T) {
	for _, pair := range [][2]string{{"", ""}, {"", "中文"}, {"data", ""}, {"\xef\xbb\xbfA\r\nB\r\nA\r\nB", "\xef\xbb\xbfZ\r\nB\r\nA\r\nC"}, {"a\x00b", "x\x00y"}, {"abaabaaba", "abXabaYaba"}} {
		a, b := []byte(pair[0]), []byte(pair[1])
		es := Diff(a, b)
		for mask := 0; mask < 1<<len(es); mask++ {
			var sel, rest []model.Edit
			for i, e := range es {
				if mask>>i&1 == 1 {
					sel = append(sel, e)
				} else {
					rest = append(rest, e)
				}
			}
			for op, part := range map[model.ActionOp][]model.Edit{model.Stage: sel, model.Drop: rest} {
				got, err := Apply(a, part)
				if err != nil {
					t.Fatal(err)
				}
				if err = VerifyUnselectedPreserved(a, b, got, es, sel, op); err != nil {
					t.Fatal(err)
				}
				if VerifyUnselectedPreserved(a, b, append(got, '!'), es, sel, op) == nil {
					t.Fatal("corruption accepted")
				}
			}
		}
	}
}

func TestMyersMinimal(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 9))
	for range 5000 {
		a, b := make([]byte, r.IntN(40)), make([]byte, r.IntN(40))
		for _, s := range [][]byte{a, b} {
			for i := range s {
				s[i] = byte(r.IntN(5))
			}
		}
		es := Diff(a, b)
		got, err := Project(a, b, es, es, model.Stage)
		if err != nil || !bytes.Equal(got, b) {
			t.Fatalf("%x -> %x: %v", a, b, err)
		}
		dp := make([]int, len(b)+1)
		for j := range dp {
			dp[j] = j
		}
		for i, x := range a {
			prev := dp[0]
			dp[0] = i + 1
			for j, y := range b {
				next := min(dp[j], dp[j+1]) + 1
				if x == y {
					next = prev
				}
				prev, dp[j+1] = dp[j+1], next
			}
		}
		cost := 0
		for _, e := range es {
			cost += len(e.OldBytes) + len(e.NewBytes)
		}
		if cost != dp[len(b)] {
			t.Fatalf("nonminimal %x -> %x cost %d", a, b, cost)
		}
	}
}

func TestConstraintsAndValidation(t *testing.T) {
	es := Diff([]byte("0a1b2c3"), []byte("XaYbZcQ"))
	atoms, err := BuildAtoms(es, [][]int{{0, 2}, {2, 3}})
	if err != nil || len(atoms) != 2 || len(atoms[0].Edits) != 3 {
		t.Fatal(atoms, err)
	}
	if _, err = BuildAtoms(es, [][]int{{4}}); err == nil {
		t.Fatal("bad index")
	}
	if _, err = Apply(nil, es); err == nil {
		t.Fatal("bad base")
	}
	if _, err = Apply([]byte("0a1b2c3"), []model.Edit{es[1], es[0]}); err == nil {
		t.Fatal("out of order")
	}
}
