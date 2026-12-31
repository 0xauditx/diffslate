// Package model defines the value records shared by analysis and execution.
// Constructors and persistence boundaries take independent copies of slices.
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

func Hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func Clone[T any](v T) T {
	// The records are composed exclusively of JSON values and byte slices.
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var out T
	if err = json.Unmarshal(data, &out); err != nil {
		panic(err)
	}
	return out
}

type TreeKind string

const (
	HEAD     TreeKind = "HEAD"
	Index    TreeKind = "Index"
	Worktree TreeKind = "Worktree"
)

type FileKind string

const (
	Missing   FileKind = ""
	Regular   FileKind = "regular"
	Symlink   FileKind = "symlink"
	Submodule FileKind = "submodule"
	Special   FileKind = "special"
)

type FileStatus string

const (
	Unchanged       FileStatus = "unchanged"
	Staged          FileStatus = "staged"
	Unstaged        FileStatus = "unstaged"
	Mixed           FileStatus = "mixed"
	Untracked       FileStatus = "untracked"
	Deleted         FileStatus = "deleted"
	Renamed         FileStatus = "renamed"
	Copied          FileStatus = "copied"
	Binary          FileStatus = "binary"
	ModeChanged     FileStatus = "mode_changed"
	StatusSymlink   FileStatus = "symlink"
	StatusSubmodule FileStatus = "submodule"
	Conflicted      FileStatus = "conflicted"
)

type TreeState struct {
	Exists   bool
	Kind     FileKind
	Mode     uint32 // Git mode, including file type
	BlobHash string
	SHA256   string
	Binary   bool
	Content  []byte
}

func (t TreeState) Equal(u TreeState) bool {
	return t.Exists == u.Exists && t.Kind == u.Kind && t.Mode == u.Mode && t.BlobHash == u.BlobHash && t.SHA256 == u.SHA256
}

type FileState struct {
	Path                                      string
	Head, Index, Worktree                     TreeState
	Status                                    FileStatus
	Staged, Unstaged, Untracked, Deleted      bool
	Renamed, Copied, Binary, ModeChanged      bool
	Symlink, Submodule, Conflicted, HasFilter bool
	Unsupported                               bool
	SourcePath                                string
}
type Snapshot struct {
	ReadOnly  bool
	RangeHead string
	Head      string
	Files     []FileState
}

func (s *Snapshot) File(path string) *FileState {
	for i := range s.Files {
		if s.Files[i].Path == path {
			return &s.Files[i]
		}
	}
	return nil
}

type ByteRange struct{ Start, End int } // half-open
type Edit struct {
	OldRange, NewRange ByteRange
	OldBytes, NewBytes []byte
}
type Atom struct {
	SharedImport bool `json:",omitempty"`
	Path         string
	Edits        []Edit
}
type SymbolRef struct {
	Side             string
	Line, Column     int
	Path, Name, Kind string
	Range            ByteRange
}
type Evidence struct {
	Reason  string
	Symbols []SymbolRef
}
type Cluster struct {
	Kind, Focus, AnalysisTier   string
	Symbols                     []SymbolRef
	BoundCount, UnresolvedCount int
	FormattingOnly              bool
	Restrictions                []string
	CanStage, CanDrop           bool

	ID, Fingerprint string
	Atoms           []Atom
	Evidence        []Evidence
}
type WatchItem struct {
	Path, Reason, Before, After string
	Line, Column                int
	Side                        string
}
type Summary struct{ Staged, Unstaged, Mixed, Untracked, Unsupported int }

type Report struct {
	Summary          Summary
	FoldedFormatting []Cluster
	SharedImports    []string

	Clusters []Cluster
	Watch    []WatchItem
}
type PlanSnapshot struct {
	ID       string
	ReadOnly bool
	Snapshot Snapshot
	Report   Report
}
type ActionOp string

const (
	Stage ActionOp = "stage"
	Drop  ActionOp = "drop"
)

type ActionFileOp struct {
	Path                                  string
	Before                                FileState
	TargetBytes                           []byte
	TargetExists                          bool
	TargetMode                            uint32
	ExpectedBeforeHash, ExpectedAfterHash string // SHA-256, empty for absent
}
type ActionPlan struct {
	PlanID, Head string
	Integrity    string
	Op           ActionOp
	Files        []ActionFileOp
	DryRun       bool
}
type TxState string

const (
	Preparing        TxState = "PREPARING"
	Prepared         TxState = "PREPARED"
	Applying         TxState = "APPLYING"
	Committed        TxState = "COMMITTED"
	RecoveryRequired TxState = "RECOVERY_REQUIRED"
	Recovered        TxState = "RECOVERED"
)

type TxFile struct {
	Before          FileState
	Permission      uint32
	After           TreeState
	AfterPermission uint32
}
type TxRecord struct {
	ID, UndoOf string
	Head       string
	State      TxState
	Op         ActionOp
	Files      []TxFile
}
