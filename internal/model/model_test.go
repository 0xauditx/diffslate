package model

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestDeterministicByteRecords(t *testing.T) {
	data := []byte{0, 0xff, 0xfe, '\r', '\n'}
	original := Snapshot{Files: []FileState{{Path: "中文", Worktree: TreeState{Content: data, Exists: true, SHA256: Hash(data)}, Index: TreeState{Content: []byte{}, Exists: true, SHA256: Hash(nil)}}}}
	clone := Clone(original)
	a, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(clone)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) || !bytes.Equal(clone.Files[0].Worktree.Content, data) {
		t.Fatal("lossy JSON")
	}
	if clone.Files[0].Index.Content == nil || clone.Files[0].Head.Content != nil || clone.Files[0].Index.Equal(clone.Files[0].Head) {
		t.Fatal("empty and absent conflated")
	}
	clone.Files[0].Worktree.Content[0] = 42
	if original.Files[0].Worktree.Content[0] != 0 {
		t.Fatal("shared mutable content")
	}
}
