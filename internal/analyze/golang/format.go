package golang

import (
	"bytes"
	"go/scanner"
	"go/token"
	"slices"
	"strings"
)

// tokens includes automatic semicolons and exact comment/literal bytes.
// The scanner strips carriage returns from raw strings and comments.
func tokens(data []byte) ([]string, bool) {
	var s scanner.Scanner
	file := token.NewFileSet().AddFile("", -1, len(data))
	s.Init(file, data, nil, scanner.ScanComments)
	var out []string
	safe := !bytes.HasPrefix(data, []byte("\xef\xbb\xbf"))
	for {
		pos, t, lit := s.Scan()
		if t == token.EOF {
			break
		}
		tail := data[file.Offset(pos):]
		if t == token.STRING && len(tail) > 0 && tail[0] == '`' {
			if n := bytes.IndexByte(tail[1:], '`'); n >= 0 {
				lit = string(tail[:n+2])
			}
		}
		if t == token.COMMENT {
			if bytes.HasPrefix(tail, []byte("//")) {
				line, _, _ := bytes.Cut(tail, []byte("\n"))
				lit = string(line)
			} else if n := bytes.Index(tail, []byte("*/")); n >= 0 {
				lit = string(tail[:n+2])
			}
			for _, prefix := range []string{"//go:", "// +build", "//line", "/*line", "//export", "//nolint"} {
				if strings.HasPrefix(lit, prefix) {
					safe = false
				}
			}
		}
		out = append(out, t.String()+"\x00"+lit)
	}
	return out, safe && s.ErrorCount == 0
}

func FormattingOnly(a, b *File) bool {
	if a == nil || b == nil || !a.Valid || !b.Valid || bytes.Equal(a.Source, b.Source) {
		return false
	}
	for _, f := range []*File{a, b} {
		for _, imp := range f.Tree.Imports {
			if imp.Path.Value == `"C"` || imp.Path.Value == "`C`" {
				return false
			}
		}
	}
	x, ok := tokens(a.Source)
	y, other := tokens(b.Source)
	return ok && other && slices.Equal(x, y)
}
