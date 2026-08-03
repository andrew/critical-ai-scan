# critical-ai-scan

This repository contains a Go scanner, a Ruby report generator, and the collected data behind a survey of explicitly disclosed AI involvement in the git history of critical open source repositories over the year to 29 July 2026. A blog post covering the results is in preparation; this README documents how the data was gathered so the numbers can be checked and reproduced.

## Repository set

The candidate list comes from the [packages.ecosyste.ms](https://packages.ecosyste.ms) critical-packages set: 8,605 packages across npm, PyPI, Maven, NuGet, RubyGems, Cargo, Go, Packagist, Conda and others, selected by dependent-repository count and download volume. Mapping those packages to their source repositories, deduplicating by canonical GitHub URL and following recorded renames, produced 5,707 distinct GitHub repositories. `excluded-repositories.txt` lists one repository dropped because its history is unrelated to the package that points at it. Of the remainder, 5,682 cloned successfully; the failures are recorded with their error text in the checkpoint and appear with empty counts in the CSV.

The package and commit metadata used to build that list came from a local cache of ecosyste.ms API responses, the same cache built for [Weekend at Bernie's](https://nesbitt.io/2026/05/08/weekend-at-bernies.html) and referred to by that name in the flag help. The cache itself is not committed here, but every repository URL, its ecosystems, package count and `dependent_repos_max` are carried into the checkpoint and CSV, so the analysis is reproducible from the files in `data/` without it.

## Commit collection

`-mode=git` makes a temporary bare clone of each repository's current default branch with `git clone --bare --single-branch --no-tags --filter=tree:0 --shallow-since=<from-48h>`, records `HEAD`, and streams `git log --no-merges --since --until` over 30 July 2025 to 29 July 2026 inclusive. Each commit contributes its SHA, author and committer identities, committer timestamp, and full message body. The clone is deleted immediately after the log is read. If the server rejects the shallow request the scanner retries once with a full-history filtered clone and marks `clone_fallback` on the record. The unit throughout is a non-merge default-branch commit bucketed by committer month in UTC, and git notes are not fetched.

Results are appended to `data/critical-ai-git-2025-07-30-2026-07-29.jsonl` as one JSON object per repository, so an interrupted run resumes from the checkpoint. Each record stores the source head SHA, per-month commit and signal counts, and every individual commit that produced a finding. `data/critical-ai-2025-07-30-2026-07-29.jsonl` is an earlier pass over the same repositories using the `commits.ecosyste.ms` API instead of local clones; it is kept for comparison and is not used in the published figures.

## Signal detection

Every commit is passed to the `detection` package from [github.com/chaoss/disclosure](https://github.com/chaoss/disclosure), pinned at commit `8c01a4374f52696a0a9aae8c55dd6ab2df71250c`. That library maintains the list of known AI agent committer emails and trailer patterns for tools including Claude Code, GitHub Copilot, Cursor, Codex, Gemini Code Assist, Amazon Q, Devin, Aider, Replit and EntireIO. The scanner runs three of its detectors:

- `committer.Detector` against the author and committer email addresses. A match is recorded as an `agent_identity` signal and treated as an autonomous-agent commit.
- `trailer.Detector` against the message body. `Co-Authored-By` trailers with a known AI email become `coauthored`, `Assisted-By` trailers become `assisted_trailer`, and tool-specific footers such as Aider's `aider:` prefix or Claude Code's "Generated with" line become `tool_attribution`.
- `toolmention.Detector` for bare tool-name mentions. This is off by default (`-low-mentions=false`) for the published run, so a commit that only says "fixed the thing Copilot suggested" is not counted.

A commit enters the headline `validated` count when it carries at least one `agent_identity`, `coauthored` or `tool_attribution` finding, or an `assisted_trailer` finding whose declared tool name matches an explicit AI tool or model string (see `explicitAITool` in `stream.go`); the extra check on `assisted_trailer` exists because that trailer is also used to credit humans and unspecified automation. The `redmonk_compatible` count is the narrower `agent_identity` + `coauthored` subset, matching the definition Stephen O'Grady used in [Who's Writing Open Source Code?](https://redmonk.com/sogrady/2026/07/30/writing-open-source/). `redmonk-repositories.txt` lists the fifteen projects from that article and `data/redmonk-control.json` holds the H1 2026 figures produced by running them through this scanner as a control. Because the scan only counts explicit disclosure it does not attempt to estimate undisclosed AI assistance, editor autocomplete, or lines of code, and a maintainer who strips a `Co-Authored-By` trailer before merging is invisible to it.

## Instruction-file inventory

`-mode=instructions` runs a second pass over the same 5,707 repositories to record which of them currently commit AI coding-agent instructions to their default branch. Each repository is cloned with `--depth=1 --filter=blob:none`, `git ls-tree -r HEAD` is scanned for `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.github/copilot-instructions.md`, `.github/instructions/*.instructions.md`, and the documented Cursor, Cline, Windsurf and Continue rule paths, and any repository with a match is then unshallowed with `--filter=blob:none` so `git log --diff-filter=A` can date the addition of each file. When the addition arrives via a rename the log is rerun with `--follow` to reach the original commit. `data/critical-github-instructions.json` holds the resulting per-repository file list, addition commits, author and committer timestamps, and a summary by kind, ecosystem and month. Presence of an instruction file is reported separately from the commit-signal figures and is not treated as evidence that any particular commit involved AI.

## Data files

| file | contents |
| --- | --- |
| [`data/critical-ai-git-2025-07-30-2026-07-29.jsonl`](data/critical-ai-git-2025-07-30-2026-07-29.jsonl) | git-mode checkpoint, one line per repository, includes every matched commit |
| [`data/critical-ai-2025-07-30-2026-07-29.jsonl`](data/critical-ai-2025-07-30-2026-07-29.jsonl) | commits.ecosyste.ms API-mode checkpoint over the same set, kept for comparison |
| [`data/critical-ai-instructions-2026-07-31.jsonl`](data/critical-ai-instructions-2026-07-31.jsonl) | instruction-mode checkpoint, one line per repository |
| [`data/critical-github-instructions.json`](data/critical-github-instructions.json) | instruction-file inventory report built from the checkpoint above |
| [`data/critical-github-summary.json`](data/critical-github-summary.json) | aggregated counts by month, ecosystem and repository, plus methodology metadata |
| [`data/critical-github-repositories.csv`](data/critical-github-repositories.csv) | one row per successfully scanned repository with head SHA and per-signal counts |
| [`data/redmonk-control.json`](data/redmonk-control.json) | H1 2026 counts for the fifteen RedMonk control repositories |
| [`data/monthly-disclosure.svg`](data/monthly-disclosure.svg) | monthly validated, declared-assistance and autonomous-agent shares |
| [`data/instruction-file-adoption.svg`](data/instruction-file-adoption.svg) | cumulative share of repositories with a committed instruction file |

[`report/README.md`](report/README.md) describes the derived files in more detail.

## Regenerating the outputs

The summary, CSV and charts are derived from the git checkpoint and instruction report by:

```sh
go run . -mode=git -git-report-only -github-only \
  -packages-cache=<ecosystems-packages-cache> \
  -commits-cache=<ecosystems-commits-cache> \
  -git-candidates=all \
  -git-exclude=excluded-repositories.txt \
  -checkpoint=data/critical-ai-git-2025-07-30-2026-07-29.jsonl \
  -from=2025-07-30T00:00:00Z -to=2026-07-29T23:59:59Z \
| ruby report/generate.rb
```

`-git-report-only` skips cloning and rebuilds the report from the existing checkpoint, so this can be run without the ecosyste.ms caches by supplying `-repositories` with a plain URL list extracted from the CSV instead of `-packages-cache`/`-commits-cache`. Running without `-git-report-only` will re-clone every repository not already present in the checkpoint; set a contact address in `-user-agent` before doing that at scale.

## License

MIT, see `LICENSE`.
