# Diffslate Architecture

This document defines the v0.1 architecture, safety invariants, and implementation boundaries of `diffslate`.

## Priority Hierarchy

```text
Data fidelity & recoverability
  > Action identity accuracy
  > Analytical honesty
  > Clustering accuracy
  > Latency
  > Visual polish
```

A clustering mistake can always be re-selected by the reviewer. A single corrupted `drop` or overwritten staged edit destroys trust permanently.

---

## Core Design Decisions

### 1. Neutral Evidence Grouping (No Automatic "Primary")

Without explicit user intent, a deterministic diff tool cannot prove whether a 3-line pricing bug fix or a 400-line cache refactor is what the developer asked for.

- Default output presents **Connected Groups** (verified semantic edges between modified symbols) and **Standalone Changes** (no verified edge to other modified symbols) at equal peer level, ordered deterministically by canonical path and fingerprint.
- **Verification Watchlist** items are pinned at the top as objective facts and are never folded away.
- Only when the user passes `--focus <symbol-or-path>` does Diffslate label connected clusters as `Focused` and disconnected clusters as `Outside Focus`.

### 2. Four-Layer Domain Model (Display vs. Mutation Separation)

Semantic grouping and safe disk mutation are deliberately separated:

| Layer | Responsibility |
| :--- | :--- |
| **`Edit`** | Exact, non-overlapping, dual-coordinate byte replacement between baseline `B` and target `T`. |
| **`Atom`** | Minimum indivisible set of `Edit`s that cannot be safely split (e.g., same-line or intra-declaration coupled edits). |
| **`Cluster`** | Group of `Atom`s linked by verified semantic edges for review display. |
| **`ActionPlan`** | Pre-validated set of exact file target bytes and index updates produced for a specific `stage` or `drop`. |

**Byte-faithful disk writes:** ASTs are used strictly for analysis and verification. Disk mutations are computed by replaying exact byte intervals from a fixed baseline `B` (`apply(B, selected)` for `stage`, `apply(B, remaining)` for `drop`), preserving untouched whitespace, comments, CRLF, BOM, and missing trailing newlines verbatim. Diffslate never re-formats whole files through `go/printer` or `go/format`.

**Shared imports boundary (v0.1-alpha):** If two clusters in the same `.go` file share a modified `import (...)` block whose ownership cannot be proven unambiguously, Diffslate still displays them separately but refuses independent partial `drop`/`stage` with a clear explanation.

### 3. Three-Tree Git Model (`HEAD`, `Index`, `Worktree`)

Diffslate reads all three Git trees plus untracked files simultaneously:

- `H → W`: combined review view (also explicitly disclosing `Staged`, `Unstaged`, `Mixed`, and `Untracked` counts — never hiding a ghost change where `HEAD == Worktree != Index`).
- `stage <id>`: applies selected `I → W` edits onto `I'`, leaving `H`, `W`, and all other staged edits untouched.
- `drop <id>`: reverts selected `I → W` edits in `W` back to `I`, never silently discarding already-staged (`H → I`) edits.
- `undo`: reverses the most recent committed write transaction (`stage` or `drop`) after verifying that affected paths still match the transaction's recorded post-state.

**v0.1-alpha write support matrix:**
- Supported: plain text files with `H = I ≠ W` (full file or verified partial atoms), tracked file deletions, explicit full-file `stage` of plain-text untracked files, while preserving unrelated staged files.
- Refused (display-only in alpha): same-path mixed `H ≠ I ≠ W`, renames/copies, binaries, mode/symlink changes, submodules, merge conflicts, paths with custom Git clean/smudge filters, `drop` on untracked files, and read-only rev-ranges (`main...HEAD`).

### 4. Go Tier-1 Analysis & Anti-Super-Node Graph

Go Tier-1 uses Go standard library `go/build`, `go/parser`, and `go/types` (zero external dependencies) with an offline source-level importer (`GOPROXY=off`, `GOTOOLCHAIN=local`):

- Respects `GOOS`, `GOARCH`, and build tags per package; never mixes mutually exclusive platform files.
- Analyzes **both Before and After snapshots** so deleted functions and deleted call sites preserve dependency evidence.
- **Edit-induced dependency edges:** hard edges connect modified symbols only when the dependency itself participates in the change (e.g., call site modified alongside callee, signature/field change with coordinated caller edit, or test function directly invoking a modified symbol). Modifying a shared utility's internal body without changing its call sites does **not** glue unrelated callers into one cluster.
- Dynamic interface dispatch, reflection, and missing external dependencies are counted explicitly as `unresolved` rather than guessed by method name.

### 5. Immutable Plans, Short Action IDs & Crash-Recoverable Transactions

- Every run writes an immutable `PlanSnapshot` under the worktree-scoped Git admin directory (`git rev-parse --git-path diffslate`), binding each actionable cluster to a deterministic 6-character short ID (e.g. `8f3a1c`), the current `HEAD`, and expected `Index`/`Worktree` hashes.
- Bare mutable ordinals (`C1`, `C2`) are never accepted for cross-process writes. If any target path drifted since the plan was created, execution refuses immediately.
- Transactions follow `PREPARING → PREPARED → APPLYING → COMMITTED` under an exclusive lockfile. Full raw before-snapshots and index blob hashes are `fsync`ed before any write begins. Interrupted transactions enter `RECOVERY_REQUIRED` and block further writes until recovered.

---

## Module Layout

```text
cmd/diffslate/            CLI entry point, flag parsing, exit codes
internal/model/           Immutable domain types, deterministic ordering & fingerprints
internal/gitx/            Offline-hardened Git subprocess layer, 3-tree capture, index primitives
internal/edit/            Dual-coordinate byte diff, Atom construction, lossless Apply()
internal/analyze/
  golang/                 Zero-dep go/build + go/parser + go/types Before/After binder & safe noise filter
  fallback/               File/hunk fallback for non-Tier-1 files
internal/cluster/         Edit-induced hard edges, weak evidence, deterministic union-find
internal/watch/           Objective Before/After verification watchlist rules
internal/plan/            Immutable PlanSnapshot, 6-char action IDs, ActionPlan safety validator
internal/tx/              Exclusive lock, persistent journal, stage/drop/undo, crash recovery
internal/render/          Terminal and JSON formatters (pure readers of model.Report)
testdata/                 Red-team invariant cases and clustering benchmarks
```

---

## Ten Hard Invariants

Every invariant is enforced by automated tests in `go test -race ./...`:

1. **Edit conservation:** No raw diff edit is dropped, duplicated, or hidden by folding.
2. **Byte-level reversibility:** `Apply(B, all_edits) == T` byte-for-byte (including CRLF, BOM, and missing trailing newline).
3. **Unselected fidelity:** Partial `stage` or `drop` never alters unselected bytes or silently widens user selection.
4. **Three-tree isolation:** `stage` mutates only `Index`, `drop` mutates only `Worktree`, neither mutates `HEAD`.
5. **Determinism:** Identical repository state and build context always produce identical groups, ordering, and short IDs.
6. **Evidence-backed edges:** Every clustering hard edge traces to concrete Before/After binding evidence; weak/unresolved signals never auto-merge.
7. **Display/write decoupling:** Unverifiable splits refuse writes cleanly while preserving full visual grouping.
8. **No stale plan re-interpretation:** Drift in `HEAD`, `Index`, or `Worktree` hashes or ambiguous IDs always fails closed.
9. **Crash recoverability:** Before-snapshots are persisted prior to first write; mid-transaction failures recover cleanly and `undo` refuses to clobber external post-tx edits.
10. **Strict offline & analytical honesty:** Zero network access, disabled external Git hooks/filters, and explicit counts for unresolved references and unsupported files.
