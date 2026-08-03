package main

import (
	"testing"
)

func TestScanOneAPICommitUsesAuthorAndCommitter(t *testing.T) {
	commit := apiCommit{
		Author:    "Copilot <198982749+Copilot@users.noreply.github.com>",
		Committer: "GitHub <noreply@github.com>",
		Message:   "Fix the build",
	}
	result := scanOneAPICommit(commit)
	if !result.Autonomous {
		t.Fatal("expected autonomous agent finding")
	}
	if result.Assisted {
		t.Fatal("did not expect assisted finding")
	}
	if len(result.Findings) != 1 || result.Findings[0].Field != "author" {
		t.Fatalf("findings = %#v", result.Findings)
	}
}

func TestScanOneAPICommitFindsDisclosedAssistance(t *testing.T) {
	commit := apiCommit{
		Author:    "Human <human@example.com>",
		Committer: "Human <human@example.com>",
		Message:   "Fix the build\n\nCo-authored-by: Claude <noreply@anthropic.com>",
	}
	result := scanOneAPICommit(commit)
	if result.Autonomous {
		t.Fatal("did not expect autonomous finding")
	}
	if !result.Assisted {
		t.Fatal("expected assisted finding")
	}
	if !result.Coauthored {
		t.Fatal("expected coauthored finding")
	}
	if result.Findings[0].Signal != "coauthored" {
		t.Fatalf("signal = %q", result.Findings[0].Signal)
	}
}

func TestScanOneAPICommitDistinguishesAssistedBy(t *testing.T) {
	commit := apiCommit{
		Author:    "Human <human@example.com>",
		Committer: "Human <human@example.com>",
		Message:   "Fix the build\n\nAssisted-By: Claude Code",
	}
	result := scanOneAPICommit(commit)
	if !result.AssistedTrailer {
		t.Fatal("expected assisted-by finding")
	}
	if result.Coauthored {
		t.Fatal("did not expect coauthored finding")
	}
	if result.Findings[0].Signal != "assisted_trailer" {
		t.Fatalf("signal = %q", result.Findings[0].Signal)
	}
}

func TestScanOneAPICommitKeepsToolMentionsOutOfHeadline(t *testing.T) {
	commit := apiCommit{
		Author:    "Human <human@example.com>",
		Committer: "Human <human@example.com>",
		Message:   "Document Copilot support",
	}
	result := scanOneAPICommit(commit)
	if result.Autonomous || result.Assisted {
		t.Fatalf("unexpected marked finding: %#v", result)
	}
	if !result.LowOnly {
		t.Fatal("expected low-confidence mention")
	}
}

func TestEmailFromIdentity(t *testing.T) {
	got := emailFromIdentity("Copilot <198982749+Copilot@users.noreply.github.com>")
	want := "198982749+copilot@users.noreply.github.com"
	if got != want {
		t.Fatalf("emailFromIdentity() = %q, want %q", got, want)
	}
}

func TestShouldScanTrailers(t *testing.T) {
	messages := []string{
		"Fix\n\nCo-authored-by: Claude <noreply@anthropic.com>",
		"Fix\n\nAssisted-By: Claude Code",
		"Generated with Claude Code",
		"aider: fix the build",
		"Fix\nEntire-Agent: Claude",
		"Fix\nReplit-Commit-Author: Agent",
	}
	for _, message := range messages {
		if !shouldScanTrailers(message) {
			t.Fatalf("expected trailer candidate for %q", message)
		}
	}
	if shouldScanTrailers("Fix the build") {
		t.Fatal("ordinary commit should skip trailer detectors")
	}
}

func TestExplicitAITool(t *testing.T) {
	for _, tool := range []string{
		"AI Tools, Manually Checked",
		"Claude Opus 4.6",
		"Cursor / Composer-2-Fast",
		"Devx/988C1e2f",
		"IBM Bob",
		"Pi:z-Ai/Glm-5.2",
	} {
		if !explicitAITool(tool) {
			t.Errorf("expected %q to be recognized as an AI tool", tool)
		}
	}
	for _, tool := range []string{
		"Automated Tooling, Human Reviewed.",
		"CLion Code Completion",
		"Dan Fandrich",
		"Jay Satiro",
	} {
		if explicitAITool(tool) {
			t.Errorf("did not expect %q to be recognized as an AI tool", tool)
		}
	}
}
