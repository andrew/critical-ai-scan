# AI contributions to critical GitHub repositories

`critical-github-summary.json`, `critical-github-repositories.csv`,
`monthly-disclosure.svg`, and `instruction-file-adoption.svg` are generated
from the Git clone scanner reports. The CSV contains one row per successfully
scanned repository and records the default-branch head used for the commit
scan. The first SVG plots the total validated rate beside the
declared-assistance and autonomous-agent-identity rates.

`critical-github-instructions.json` is a separate inventory of committed
repository guidance for coding agents. It covers `AGENTS.md`, `CLAUDE.md`,
`GEMINI.md`, and documented Copilot, Cursor, Cline, Windsurf, and Continue rule
paths. Presence is measured from each repository's current default-branch tree.
It is not treated as evidence that any commit involved AI.

Each matching file records its path, category, addition commit, author time,
and committer time. The history lookup prefers the commit that directly added
the current path. If the path arrived through a rename, it follows the rename
to the original addition. Monthly additions use committer time. Repository
shares use successfully scanned repositories as the denominator; failed
repository URLs remain in the report.

`instruction-file-adoption.svg` counts each repository once, in the month its
earliest current instruction file was added. It plots the cumulative share of
successfully scanned repositories. Deleted files are absent, so this is a
current-head cohort rather than a reconstruction of the files present in each
past month.

The summary JSON also records instruction-file presence by package ecosystem.
Each ecosystem uses successfully scanned repositories mapped to that ecosystem
as its denominator. Repositories that publish to several ecosystems appear in
each one.

Generate the commit summary, repository CSV, and chart by piping a full
commit-scanner report to:

```sh
ruby report/generate.rb
```

The period is 30 July 2025 through 29 July 2026. Merge commits are excluded.
The first and last July buckets are partial months. Ecosystem totals overlap
when a repository publishes packages to more than one ecosystem.
The chart omits the two-day July 2025 bucket and includes the first 29 days of
July 2026.
