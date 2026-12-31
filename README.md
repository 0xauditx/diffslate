<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/wordmark-dark.svg" />
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/wordmark-light.svg" />
  <img src="docs/assets/wordmark-light.svg" width="300" alt="diffslate" />
</picture>

### Scope control for AI-generated git diffs.

Stop coding agents from sneaking drive-by refactors, config drift, and deleted tests into your commits.

[![Status](https://img.shields.io/badge/status-pre--v0.1%20design-4F46E5?style=flat-square)](#roadmap)
[![Execution](https://img.shields.io/badge/local--only-0%20LLM%20%C2%B7%200%20upload-1E293B?style=flat-square)](#how-it-works)
[![Engine](https://img.shields.io/badge/engine-Go%20%C2%B7%20symbol%20graph-1E293B?style=flat-square)](#accuracy--limits)
[![License](https://img.shields.io/badge/license-Apache--2.0-1E293B?style=flat-square)](#license)

[Why Diffslate](#why-diffslate) · [How It Works](#how-it-works) · [Workflow](#workflow) · [Accuracy &amp; Limits](#accuracy--limits) · [Roadmap](#roadmap)

</div>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/before-after-dark.svg" />
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/before-after-light.svg" />
    <img src="docs/assets/before-after-light.svg" width="100%" alt="Before and after comparison: raw git diff mixes 26 files in alphabetical order; diffslate splits them into Primary Cluster C1, Isolated Side-Quests C2 and C3, Folded Formatting Noise N1, and a Verification Watchlist with one-command drop and stage." />
  </picture>
</p>

## Why Diffslate?

You ask Claude Code, Codex, or Cursor to fix one bug. Two minutes later, `git diff` drops 26 files in alphabetical order — tangling the actual fix with an unrequested cache refactor, a tweaked global timeout, 10 formatting-only files, and two deleted tests.

Diffslate sits right before `git commit`. It splits your local diff by **symbol- and hunk-level dependencies**, flags isolated side-quests and test/contract shifts, and lets you `stage` or safely `drop` any cluster in one command.

| Capability | `git diff` / `delta` | File Diff UIs (`difit` / `tuicr`) | Repo &amp; PR Graphs (`sem` / `PR Lens`) | `diffslate` |
| :--- | :---: | :---: | :---: | :---: |
| Splits mixed diffs into symbol-connected clusters | ❌ | ❌ | Partial | ✅ |
| Isolates 0-edge drive-by refactors from the primary change | ❌ | ❌ | ❌ | ✅ |
| Separates AST-verified formatting &amp; import noise (expandable) | ❌ | ❌ | Partial | ✅ |
| Surfaces deleted/skipped tests &amp; contract shifts up front | ❌ | ❌ | Partial | ✅ |
| One-command cluster `stage` &amp; reversible `drop` / `undo` | ❌ | ❌ | ❌ | ✅ |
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

**Why symbol-level clustering matters:** Naive file- or package-import graphs suffer from *super-node collapse* — if `cmd/app` imports both `internal/pricing` and `internal/cache`, an unrelated drive-by cache refactor gets glued straight into your pricing bug fix. Diffslate connects **only modified symbols and hunks** linked by actual calls, shared modified types, or source↔test pairings, even separating unrelated hunks within the same file.

<a id="workflow"></a>

## Workflow

> [!NOTE]
> Diffslate is in **pre-v0.1 design and implementation**. The commands below reflect the locked v0.1 CLI specification.

### 1. Split your working tree before committing

```sh
# Inspect uncommitted AI edits in the terminal (working tree vs HEAD)
diffslate

# Or inspect a branch range before opening a PR
diffslate main...HEAD
```

### 2. Drop side-quests, stage only what you asked for

Every `drop` writes an exact recovery patch to `.git/diffslate/undo/` before touching your working tree.

```sh
diffslate drop C2 C3     # safely revert unrequested side-quests
diffslate undo           # restore the last dropped cluster immediately
diffslate stage C1       # stage only the verified primary cluster (no manual git add -p)
```

### 3. Open the offline review slate or run a pre-commit gate

```sh
diffslate --ui                         # embedded offline 3-pane HTML slate (0 external requests)
diffslate check --fail-on-removed-tests
diffslate export --pr                  # restrained Markdown walkthrough for what you kept
```

<a id="accuracy--limits"></a>

## Accuracy &amp; Limits

Diffslate displays its analysis tier on every cluster instead of pretending every language has a zero-error call graph.

| Tier | Languages | Clustering Basis | UI Badge |
| :--- | :--- | :--- | :--- |
| **Tier 1** | **Go** (initial), **TypeScript / JavaScript** | Native AST, symbol &amp; method bindings, direct calls, shared type refs, test pairing | `symbol-verified` + unresolved dynamic call count |
| **Tier 2** | Python, Rust *(promoting to Tier 1)*, other files | Import graph, directory proximity, AST formatting normalization | `file-level fallback` |

- **"Isolated" means *no static edge found*, not guaranteed junk.** Docs, YAML configs, reflection, DI containers, and event buses can wire code without static call edges. Diffslate flags them for verification and never reverts anything without an explicit `drop`.
- **Unresolved dynamic calls are disclosed, never guessed.** Interface dispatch or reflection that cannot be bound statically is reported as an unresolved count instead of name-matching unrelated methods.
- **Formatting folding never hides the raw diff.** Every folded noise cluster shows its exact file/line count and expands to the untouched `git diff` in one click.
- **Zero cloud, zero LLM required.** Core splitting, watchlist scanning, and rollback are deterministic and offline.

<details>
<summary><strong>Explicit non-goals for v0.1</strong></summary>

- Not a full-repository architecture diagram generator.
- Not a hosted SaaS, cloud review board, or GitHub PR comment bot.
- Not an autonomous AI bug finder or black-box risk scorer.
- Not a replacement IDE.

</details>

<a id="roadmap"></a>

## Roadmap

- [x] Landscape audit across 50+ diff, graph, and agent-review tools + real-repo Go AST validation
- [ ] **v0.1-alpha** — Single-binary Go CLI, Go Tier-1 symbol/hunk clustering, AST noise separation, objective test/contract watchlist, reversible `drop` / `stage` / `undo`
- [ ] **v0.1** — Embedded offline `--ui`, TypeScript/JS Tier-1 support, public clustering &amp; super-node benchmark suite
- [ ] **v0.2** — Multi-round re-review checkpoints (highlighting unchanged functions whose callers, callees, or shared types shifted in follow-up AI edits) and restrained `export --pr`

<a id="license"></a>

## License

Apache-2.0
