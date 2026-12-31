<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/wordmark-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/wordmark-light.svg" />
  <img src="docs/assets/wordmark-light.svg" width="300" alt="diffslate" />
</picture>

### Scope control for AI-generated git diffs.

Stop coding agents from sneaking drive-by refactors, config drift, and deleted tests into your commits.

[![Status](https://img.shields.io/badge/status-v0.1--alpha-4F46E5?style=flat-square)](#roadmap)
[![Execution](https://img.shields.io/badge/local--only-0%20LLM%20%C2%B7%200%20upload-1E293B?style=flat-square)](#how-it-works)
[![Engine](https://img.shields.io/badge/engine-Go%20%C2%B7%20symbol%20graph-1E293B?style=flat-square)](#accuracy--limits)
[![License](https://img.shields.io/badge/license-Apache--2.0-1E293B?style=flat-square)](#license)

[Why Diffslate](#why-diffslate) · [How It Works](#how-it-works) · [Workflow](#workflow) · [Architecture](docs/architecture.md) · [Roadmap](#roadmap)

</div>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/before-after-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/before-after-light.svg" />
    <img src="docs/assets/before-after-light.svg" width="100%" alt="Before and after comparison: raw git diff mixes 26 files in alphabetical order; diffslate splits them into Connected Group 4d2b09, Standalone Groups 8f3a1c and b91e74, Folded Formatting N1, and a Verification Watchlist with plan-bound drop and stage commands." />
  </picture>
</p>

## Why Diffslate?

You ask Claude Code, Codex, or Cursor to fix one bug. Two minutes later, `git diff` drops 26 files in alphabetical order — tangling the actual fix with an unrequested cache refactor, a tweaked global timeout, 10 formatting-only files, and two deleted tests.

Diffslate sits right before `git commit`. It reads all three Git trees (`HEAD`, `Index`, `Worktree`), splits your local diff by **edit-induced symbol dependencies**, surfaces objective test/contract shifts, and lets you `stage` or safely `drop` independently verified clusters using plan-bound short IDs.

| Capability | `git diff` / `delta` | File Diff UIs (`difit` / `tuicr`) | Repo &amp; PR Graphs (`sem` / `PR Lens`) | `diffslate` |
| :--- | :---: | :---: | :---: | :---: |
| Splits mixed diffs into edit-induced symbol groups | ❌ | ❌ | Partial | ✅ |
| Separates disconnected standalone edits without guessing intent | ❌ | ❌ | ❌ | ✅ |
| Conservative token-verified whitespace folding (expandable) | ❌ | ❌ | Partial | ✅ |
| Surfaces deleted/skipped tests &amp; contract shifts up front | ❌ | ❌ | Partial | ✅ |
| Plan-bound cluster `stage`, `drop` &amp; crash-recoverable `undo` | ❌ | ❌ | ❌ | ✅ |
| 100% local single binary, 0 cloud upload, 0 LLM required | ✅ | ✅ | Partial | ✅ |

<a id="how-it-works"></a>

## How It Works

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/architecture-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/architecture-light.svg" />
    <img src="docs/assets/architecture-light.svg" width="100%" alt="Diffslate local engine pipeline: reads local git diffs, normalizes AST formatting noise, builds a symbol- and hunk-level dependency graph, splits connected clusters from isolated side-quests, scans objective verification watchlists, and executes reversible stage, drop, and undo actions." />
  </picture>
</p>

**Why edit-induced symbol clustering matters:** Naive package-import graphs suffer from *super-node collapse* — if `cmd/app` imports both `internal/pricing` and `internal/cache`, or if an agent also tweaks a shared `logger.Info`, unrelated edits glue into one giant blob. Diffslate connects modified symbols only where the dependency itself participates in the change, separates display grouping from disk mutation, and replays exact byte intervals from a fixed baseline rather than re-formatting files. See [Architecture](docs/architecture.md) for the ten hard invariants.

<a id="workflow"></a>

## Workflow

> [!NOTE]
> **v0.1-alpha is available.** Go Tier-1 analysis, 3-tree capture, plan-bound `stage`/`drop`/`undo`/`recover`, `check`, `--focus`, `--json`, and read-only rev-ranges work today (build locally with `go build -o diffslate ./cmd/diffslate`). Embedded `--ui` is planned for `v0.1`.

### 1. Inspect all three Git trees before committing

```sh
# Inspect local changes across HEAD, Index, and Worktree (saves an immutable plan)
diffslate

# Focus on a specific symbol or file to highlight unrelated groups explicitly
diffslate --focus pricing.Calculate

# Inspect a branch range (read-only)
diffslate main...HEAD
```

### 2. Drop unwanted groups, stage only what belongs

Cross-process writes require the 6-character plan-bound ID (never mutable `C1`/`C2` ordinals). `drop` reverts only unstaged edits against `Index` and persists full raw before-snapshots under your worktree's Git admin directory before touching any file.

```sh
diffslate drop 8f3a1c b91e74   # revert verified standalone edits (auto-saves tx snapshot)
diffslate undo                 # reverse the last committed stage or drop transaction
diffslate stage 4d2b09         # stage only the verified group (preserves other staged files)
```

### 3. Gate regressions or inspect in JSON / offline UI

```sh
diffslate check --fail-on-removed-tests   # defaults to Index (staged changes) in pre-commit
diffslate --json                          # machine-readable report for scripts & benchmarks
diffslate --ui                            # embedded offline review slate (v0.1)
```

<a id="accuracy--limits"></a>

## Accuracy &amp; Limits

Diffslate displays its analysis tier on every cluster instead of pretending every language has a zero-error call graph.

| Tier | Languages | Clustering Basis | UI Badge |
| :--- | :--- | :--- | :--- |
| **Tier 1** | **Go** (initial, zero-dep stdlib `go/types`), **TypeScript / JavaScript** *(next)* | Before/After AST &amp; type bindings, edit-induced calls, shared type refs, conservative whitespace folding | Binding coverage + unresolved call count |
| **Tier 2** | Other languages &amp; non-code files | File/hunk grouping (no call graph or AST formatting claims) | `file-level fallback` |

- **No automatic "Primary" guessing.** Without `--focus`, all independent groups appear as peers (`Connected` or `Standalone`) so a 400-line stray refactor never outranks a 3-line core fix.
- **Display and write safety are decoupled.** If two groups in one file share an ambiguous `import` edit (or touch mixed `H≠I≠W`, binary, symlink, rename, or custom Git filter paths), Diffslate still groups them visually but refuses unsafe partial writes cleanly.
- **Unresolved dynamic calls are disclosed, never guessed.** Interface dispatch, reflection, or missing offline packages are reported as explicit unresolved counts instead of name-matching unrelated methods.
- **Conservative noise folding.** Only token-identical whitespace changes in supported languages are folded (protecting `//go:build`, `//go:embed`, `//nolint`, cgo, and comments), and every folded file expands to the untouched raw diff.

<details>
<summary><strong>Explicit non-goals for v0.1</strong></summary>

- Not a full-repository architecture diagram generator.
- Not a hosted SaaS, cloud review board, or GitHub PR comment bot.
- Not an autonomous AI bug finder or black-box risk scorer.
- Not a replacement IDE.

</details>

<a id="roadmap"></a>

## Roadmap

- [x] Landscape audit across 50+ diff, graph, and agent-review tools + [architecture &amp; 10 hard invariants](docs/architecture.md)
- [x] **v0.1-alpha** — Zero-dep Go CLI, 3-tree Git capture, lossless byte diff engine, crash-recoverable `stage` / `drop` / `undo` with plan-bound 6-char IDs, offline `go/types` clustering, objective watchlist &amp; internal red-team suite
- [ ] **v0.1** — Embedded offline `--ui`, TypeScript/JS Tier-1 support, same-path mixed `I→W` writes, public benchmark suite
- [ ] **v0.2** — Multi-round re-review checkpoints (surfacing unchanged functions whose callers, callees, or shared types shifted) and restrained `export --pr`

<a id="license"></a>

## License

Apache-2.0
