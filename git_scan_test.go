package main

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadGitCommitParsesMultilineMessageAndBothDates(t *testing.T) {
	input := strings.Join([]string{
		"abc123",
		"parent1 parent2",
		"2025-01-01T10:00:00Z",
		"2026-02-03T12:30:00Z",
		"Copilot",
		"198982749+Copilot@users.noreply.github.com",
		"GitHub",
		"noreply@github.com",
		"Subject\n\nBody\n",
	}, "\x00") + "\x00"

	commit, err := readGitCommit(bufio.NewReader(strings.NewReader(input)))
	if err != nil {
		t.Fatal(err)
	}
	if commit.SHA != "abc123" || commit.Timestamp != "2026-02-03T12:30:00Z" {
		t.Fatalf("commit = %#v", commit)
	}
	if !commit.Merge {
		t.Fatal("expected merge commit from two parents")
	}
	if commit.Author != "Copilot <198982749+Copilot@users.noreply.github.com>" {
		t.Fatalf("author = %q", commit.Author)
	}
	if commit.Message != "Subject\n\nBody\n" {
		t.Fatalf("message = %q", commit.Message)
	}
}

func TestScanGitLogUsesCommitterDateAndFindsAgentAuthor(t *testing.T) {
	from := time.Date(2025, 7, 30, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 7, 29, 23, 59, 59, 0, time.UTC)
	record := strings.Join([]string{
		"abc123",
		"parent",
		"2020-01-01T10:00:00Z",
		"2026-02-03T12:30:00Z",
		"Copilot",
		"198982749+Copilot@users.noreply.github.com",
		"GitHub",
		"noreply@github.com",
		"Fix the build\n",
	}, "\x00") + "\x00"

	findings, summary, months, oldest, newest, err := scanGitLog(
		bytes.NewBufferString(record),
		"https://github.com/example/project",
		from,
		to,
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Commits != 1 || summary.Autonomous != 1 || summary.Marked != 1 {
		t.Fatalf("summary = %#v", summary)
	}
	if months["2026-02"].Marked != 1 {
		t.Fatalf("months = %#v", months)
	}
	if len(findings) != 1 || findings[0].Timestamp != "2026-02-03T12:30:00Z" {
		t.Fatalf("findings = %#v", findings)
	}
	if oldest != newest || oldest != "2026-02-03T12:30:00Z" {
		t.Fatalf("oldest/newest = %q/%q", oldest, newest)
	}
}

func TestScanGitLogFiltersExactWindow(t *testing.T) {
	from := time.Date(2025, 7, 30, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 7, 29, 23, 59, 59, 0, time.UTC)
	record := strings.Join([]string{
		"abc123",
		"parent",
		"2025-01-01T10:00:00Z",
		"2025-07-29T23:59:59Z",
		"Human",
		"human@example.com",
		"Human",
		"human@example.com",
		"Before window\n",
	}, "\x00") + "\x00"

	_, summary, _, _, _, err := scanGitLog(
		bytes.NewBufferString(record),
		"https://github.com/example/project",
		from,
		to,
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Commits != 0 {
		t.Fatalf("commits = %d", summary.Commits)
	}
}

func TestGitCloneURL(t *testing.T) {
	got := gitCloneURL("https://github.com/Owner/Repo")
	if got != "https://github.com/Owner/Repo.git" {
		t.Fatalf("gitCloneURL() = %q", got)
	}
}

func TestGitCloneArgsCanFallBackToFullHistory(t *testing.T) {
	options := gitOptions{
		UserAgent:   "research (research@example.com)",
		CloneFilter: "tree:0",
	}
	shallow := gitCloneArgs(
		options,
		"https://github.com/example/repo.git",
		"/tmp/repository.git",
		"2025-07-28T00:00:00Z",
	)
	full := gitCloneArgs(
		options,
		"https://github.com/example/repo.git",
		"/tmp/repository.git",
		"",
	)

	if !sliceContains(shallow, "--shallow-since=2025-07-28T00:00:00Z") {
		t.Fatalf("shallow clone args = %#v", shallow)
	}
	if sliceContains(full, "--shallow-since=2025-07-28T00:00:00Z") {
		t.Fatalf("full clone args = %#v", full)
	}
	if !sliceContains(full, "--filter=tree:0") {
		t.Fatalf("full clone lost object filter: %#v", full)
	}
	if !adjacentSliceItems(full, "credential.helper=", "-c") {
		t.Fatalf("clone args do not disable credential helpers: %#v", full)
	}
	if !sliceContains(full, "core.askPass=/usr/bin/false") {
		t.Fatalf("clone args do not disable askpass: %#v", full)
	}
}

func TestRunGitModeReportOnlyDoesNotClonePendingRepository(t *testing.T) {
	repositoriesPath := filepath.Join(t.TempDir(), "repositories.txt")
	if err := os.WriteFile(
		repositoriesPath,
		[]byte("https://github.com/example/not-a-real-repository\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	report, err := runGitMode(gitOptions{
		RepositoriesFile: repositoriesPath,
		CheckpointPath:   filepath.Join(t.TempDir(), "checkpoint.jsonl"),
		FromRaw:          "2025-07-30T00:00:00Z",
		ToRaw:            "2026-07-29T23:59:59Z",
		UserAgent:        "research (research@example.com)",
		Workers:          1,
		CloneFilter:      "tree:0",
		ReportOnly:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.RepositoriesScanned != 0 || report.RepositoriesFailed != 0 {
		t.Fatalf("unexpected report coverage: %#v", report)
	}
}

func TestExcludeGitTargets(t *testing.T) {
	exclusionsPath := filepath.Join(t.TempDir(), "excluded.txt")
	if err := os.WriteFile(
		exclusionsPath,
		[]byte("https://github.com/example/excluded\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	targets, err := excludeGitTargets([]gitTarget{
		{URL: "https://github.com/example/included"},
		{URL: "https://github.com/example/excluded"},
	}, exclusionsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].URL != "https://github.com/example/included" {
		t.Fatalf("filtered targets = %#v", targets)
	}
}

func sliceContains(items []string, wanted string) bool {
	for _, item := range items {
		if item == wanted {
			return true
		}
	}
	return false
}

func adjacentSliceItems(items []string, item, next string) bool {
	for index, value := range items {
		if value == item && index+1 < len(items) && items[index+1] == next {
			return true
		}
	}
	return false
}
