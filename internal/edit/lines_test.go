package edit

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/0xauditx/diffslate/internal/model"
)

func TestLines(t *testing.T) {
	for _, pair := range [][2]string{{"", "a\r\n"}, {"x\n", ""}, {"a\nb\nc\n", "aa\r\nbb\nc\n"}, {"\xef\xbb\xbfA\r\nb\nlast", "\xef\xbb\xbfA\r\nB\r\nLast!"}} {
		a, b := []byte(pair[0]), []byte(pair[1])
		es := DiffLines(a, b)
		got, err := Project(a, b, es, es, model.Stage)
		if err != nil || len(es) != 1 || !bytes.Equal(got, b) {
			t.Fatal(es, err)
		}
	}
}

func largeLines() ([]byte, []byte) {
	var a, b bytes.Buffer
	for i := range 1500 {
		fmt.Fprintf(&a, "%04d this is a long line of text x\n", i)
		suffix := 'x'
		if i%5 == 0 {
			suffix = 'y'
		}
		fmt.Fprintf(&b, "%04d this is a long line of text %c\n", i, suffix)
	}
	return a.Bytes(), b.Bytes()
}

func TestLines50KB300Changes(t *testing.T) {
	a, b := largeLines()
	start := time.Now()
	es := DiffLines(a, b)
	elapsed := time.Since(start)
	t.Logf("%d bytes, %d edits in %s", len(a), len(es), elapsed)
	got, err := Apply(a, es)
	if len(es) != 300 || err != nil || !bytes.Equal(got, b) || elapsed >= 50*time.Millisecond {
		t.Fatal(elapsed, err)
	}
}
func BenchmarkLines50KB300Changes(b *testing.B) {
	a, z := largeLines()
	for b.Loop() {
		DiffLines(a, z)
	}
}
