package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	instructionTestRepositoryURL = "https://github.com/example/project"
	instructionTestUserAgent     = "research (research@example.com)"
)

func TestClassifyInstructionFile(t *testing.T) {
	tests := map[string]string{
		agentsInstructionFile:                        instructionKindAgents,
		"backend/" + agentsInstructionFile:           instructionKindAgents,
		claudeInstructionFile:                        instructionKindClaude,
		"docs/" + claudeInstructionFile:              instructionKindClaude,
		geminiInstructionFile:                        instructionKindGemini,
		".github/copilot-instructions.md":            instructionKindGitHubCopilot,
		".github/instructions/tests.instructions.md": instructionKindGitHubCopilot,
		".cursor/rules/project.mdc":                  instructionKindCursor,
		"frontend/.cursor/rules/components.mdc":      instructionKindCursor,
		".cursorrules":                               instructionKindCursor,
		".clinerules/testing.md":                     instructionKindCline,
		".clinerules/architecture.txt":               instructionKindCline,
		".windsurf/rules/project.md":                 instructionKindWindsurf,
		"frontend/.windsurf/rules/components.md":     instructionKindWindsurf,
		".windsurfrules":                             instructionKindWindsurf,
		".continue/rules/project.md":                 instructionKindContinue,
	}

	for path, wanted := range tests {
		got, ok := classifyInstructionFile(path)
		if !ok || got != wanted {
			t.Errorf("classifyInstructionFile(%q) = %q, %t; want %q, true", path, got, ok, wanted)
		}
	}

	for _, path := range []string{
		"agents.md",
		"CLAUDE.local.md",
		".github/instructions/README.md",
		".cursor/rules/project.md",
		".continue/rules/project.txt",
		"docs/copilot-instructions.md",
	} {
		if got, ok := classifyInstructionFile(path); ok {
			t.Errorf("classifyInstructionFile(%q) = %q, true; want no match", path, got)
		}
	}
}

func TestInstructionHistoryFetchOmitsBlobs(t *testing.T) {
	args := instructionHistoryFetchArgs()
	if !sliceContains(args, "--filter=blob:none") {
		t.Fatalf("history fetch args = %#v", args)
	}
}

func TestSortInstructionTargetsStartsWithLowestActivityHint(t *testing.T) {
	targets := []gitTarget{
		{URL: "https://github.com/example/busy", PastYearCommitHint: 100},
		{URL: "https://github.com/example/quiet", PastYearCommitHint: 0},
		{URL: "https://github.com/example/moderate", PastYearCommitHint: 10},
	}

	sortInstructionTargets(targets)

	if targets[0].URL != "https://github.com/example/quiet" ||
		targets[1].URL != "https://github.com/example/moderate" ||
		targets[2].URL != "https://github.com/example/busy" {
		t.Fatalf("sorted targets = %#v", targets)
	}
}

func TestDiscardIncompleteInstructionHistory(t *testing.T) {
	records := map[string]instructionCheckpointRecord{
		"complete": {
			Repository: instructionRepository{
				Files:          []instructionFile{{Path: agentsInstructionFile}},
				HistoryFetched: true,
			},
		},
		"incomplete": {
			Repository: instructionRepository{
				Files:        []instructionFile{{Path: claudeInstructionFile}},
				HistoryError: "interrupted",
			},
		},
		"negative": {
			Repository: instructionRepository{},
		},
	}

	discardIncompleteInstructionHistory(records)

	if _, ok := records["incomplete"]; ok {
		t.Fatal("incomplete history record was retained")
	}
	if _, ok := records["complete"]; !ok {
		t.Fatal("complete history record was removed")
	}
	if _, ok := records["negative"]; !ok {
		t.Fatal("negative record was removed")
	}
}

func TestInstructionHistoryTimeoutStartsAfterSemaphoreWait(t *testing.T) {
	semaphore := make(chan struct{}, 1)
	semaphore <- struct{}{}
	type historyContextResult struct {
		ctx     context.Context
		release func()
		err     error
	}
	resultChannel := make(chan historyContextResult)

	go func() {
		ctx, release, err := instructionHistoryContext(
			context.Background(),
			semaphore,
			50*time.Millisecond,
		)
		resultChannel <- historyContextResult{ctx: ctx, release: release, err: err}
	}()

	time.Sleep(100 * time.Millisecond)
	<-semaphore
	result := <-resultChannel
	if result.err != nil {
		t.Fatal(result.err)
	}
	defer result.release()

	select {
	case <-result.ctx.Done():
		t.Fatal("history timeout elapsed while waiting for the semaphore")
	default:
	}
}

func TestScanInstructionTargetCleansUpAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tempRoot := t.TempDir()

	result := scanInstructionTarget(
		gitTarget{
			URL:      instructionTestRepositoryURL,
			CloneURL: instructionTestRepositoryURL + ".git",
		},
		instructionOptions{
			Context:      ctx,
			TempRoot:     tempRoot,
			CloneTimeout: time.Minute,
			UserAgent:    instructionTestUserAgent,
		},
	)

	if result.Err == nil {
		t.Fatal("expected cancelled scan to fail")
	}
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary clone was not removed: %#v", entries)
	}
}

func TestCurrentInstructionFilesAndHistoryFollowRename(t *testing.T) {
	repositoryDir := t.TempDir()
	runInstructionTestGit(t, repositoryDir, nil, "init")
	runInstructionTestGit(t, repositoryDir, nil, "config", "user.name", "Research Test")
	runInstructionTestGit(t, repositoryDir, nil, "config", "user.email", "research@example.com")
	runInstructionTestGit(t, repositoryDir, nil, "config", "commit.gpgsign", "false")

	writeInstructionTestFile(t, repositoryDir, "README.md", "test\n")
	runInstructionTestGit(t, repositoryDir, commitEnvironment("2024-12-01T10:00:00Z"), "add", "README.md")
	runInstructionTestGit(
		t,
		repositoryDir,
		commitEnvironment("2024-12-01T10:00:00Z"),
		"commit",
		"-m",
		"Initial commit",
	)

	writeInstructionTestFile(t, repositoryDir, claudeInstructionFile, "Run tests before committing.\n")
	writeInstructionTestFile(
		t,
		repositoryDir,
		".github/copilot-instructions.md",
		"Use the existing style.\n",
	)
	runInstructionTestGit(t, repositoryDir, commitEnvironment("2025-02-03T12:30:00Z"), "add", "-f", ".")
	runInstructionTestGit(
		t,
		repositoryDir,
		commitEnvironment("2025-02-03T12:30:00Z"),
		"commit",
		"-m",
		"Add agent instructions",
	)
	additionCommit := runInstructionTestGit(t, repositoryDir, nil, "rev-parse", "HEAD")

	if err := os.MkdirAll(filepath.Join(repositoryDir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	runInstructionTestGit(
		t,
		repositoryDir,
		nil,
		"mv",
		claudeInstructionFile,
		"docs/"+claudeInstructionFile,
	)
	runInstructionTestGit(
		t,
		repositoryDir,
		commitEnvironment("2025-03-04T09:15:00Z"),
		"commit",
		"-m",
		"Move Claude instructions",
	)

	files, err := currentInstructionFiles(
		context.Background(),
		repositoryDir,
		instructionTestUserAgent,
	)
	if err != nil {
		t.Fatal(err)
	}
	repository := instructionRepository{
		URL:             instructionTestRepositoryURL,
		SourceAvailable: true,
		Files:           files,
		HistoryFetched:  true,
	}
	populateInstructionHistory(
		context.Background(),
		repositoryDir,
		instructionTestUserAgent,
		&repository,
	)

	if len(repository.Files) != 2 {
		t.Fatalf("files = %#v", repository.Files)
	}
	claude := findInstructionFile(t, repository.Files, "docs/"+claudeInstructionFile)
	if claude.AddedCommit != additionCommit {
		t.Fatalf("added commit = %q, want %q", claude.AddedCommit, additionCommit)
	}
	if claude.AddedCommitterAt != "2025-02-03T12:30:00Z" || !claude.HistoryComplete {
		t.Fatalf("Claude history = %#v", claude)
	}
	if repository.HistoryError != "" {
		t.Fatalf("history error = %q", repository.HistoryError)
	}
}

func TestInstructionHistoryPrefersCurrentPathAdditionOverCopySource(t *testing.T) {
	repositoryDir := t.TempDir()
	runInstructionTestGit(t, repositoryDir, nil, "init")
	runInstructionTestGit(t, repositoryDir, nil, "config", "user.name", "Research Test")
	runInstructionTestGit(t, repositoryDir, nil, "config", "user.email", "research@example.com")
	runInstructionTestGit(t, repositoryDir, nil, "config", "commit.gpgsign", "false")

	content := "Use the repository conventions and run the tests before committing.\n"
	writeInstructionTestFile(t, repositoryDir, "docs/license.md", content)
	runInstructionTestGit(t, repositoryDir, commitEnvironment("2014-10-31T12:20:34Z"), "add", ".")
	runInstructionTestGit(
		t,
		repositoryDir,
		commitEnvironment("2014-10-31T12:20:34Z"),
		"commit",
		"-m",
		"Add source document",
	)

	writeInstructionTestFile(t, repositoryDir, ".github/copilot-instructions.md", content)
	runInstructionTestGit(t, repositoryDir, commitEnvironment("2026-04-23T00:19:52Z"), "add", ".")
	runInstructionTestGit(
		t,
		repositoryDir,
		commitEnvironment("2026-04-23T00:19:52Z"),
		"commit",
		"-m",
		"Add Copilot instructions",
	)
	additionCommit := runInstructionTestGit(t, repositoryDir, nil, "rev-parse", "HEAD")

	commit, _, committerAt, err := findInstructionAddition(
		context.Background(),
		repositoryDir,
		instructionTestUserAgent,
		".github/copilot-instructions.md",
	)
	if err != nil {
		t.Fatal(err)
	}
	if commit != additionCommit || committerAt != "2026-04-23T00:19:52Z" {
		t.Fatalf("addition = %q at %q, want %q at 2026-04-23", commit, committerAt, additionCommit)
	}
}

func TestSummarizeInstructionRepositoriesCountsRepositoriesOncePerKind(t *testing.T) {
	repositories := []instructionRepository{
		{
			URL:             "https://github.com/example/one",
			SourceAvailable: true,
			Files: []instructionFile{
				{
					Kind:             instructionKindAgents,
					Path:             agentsInstructionFile,
					AddedCommitterAt: "2026-01-02T00:00:00Z",
					HistoryComplete:  true,
				},
				{
					Kind:             instructionKindAgents,
					Path:             "docs/" + agentsInstructionFile,
					AddedCommitterAt: "2026-02-03T00:00:00Z",
					HistoryComplete:  true,
				},
			},
		},
		{
			URL:             "https://github.com/example/two",
			SourceAvailable: true,
			Files: []instructionFile{
				{
					Kind:             instructionKindClaude,
					Path:             claudeInstructionFile,
					AddedCommitterAt: "2026-02-04T00:00:00Z",
					HistoryComplete:  true,
				},
			},
		},
		{
			URL:             "https://github.com/example/three",
			SourceAvailable: true,
		},
	}

	summary := summarizeInstructionRepositories(repositories, 3)

	if summary.RepositoriesWithFiles != 2 || summary.Files != 3 {
		t.Fatalf("summary = %#v", summary)
	}
	if summary.ByKind[instructionKindAgents].Repositories != 1 ||
		summary.ByKind[instructionKindAgents].Files != 2 {
		t.Fatalf("agents summary = %#v", summary.ByKind[instructionKindAgents])
	}
	if summary.RepositoryShare != 2.0/3.0 {
		t.Fatalf("repository share = %f", summary.RepositoryShare)
	}
	if summary.AddedByCommitterMonth["2026-02"] != 2 {
		t.Fatalf("monthly additions = %#v", summary.AddedByCommitterMonth)
	}
	if summary.RepositoriesFirstAddedByCommitterMonth["2026-01"] != 1 ||
		summary.RepositoriesFirstAddedByCommitterMonth["2026-02"] != 1 {
		t.Fatalf(
			"first repository additions = %#v",
			summary.RepositoriesFirstAddedByCommitterMonth,
		)
	}
	if summary.RepositoriesCumulativeByCommitterMonth["2026-02"] != 2 ||
		summary.RepositoryCumulativeShareByCommitterMonth["2026-02"] != 2.0/3.0 {
		t.Fatalf(
			"cumulative repository additions = %#v, shares = %#v",
			summary.RepositoriesCumulativeByCommitterMonth,
			summary.RepositoryCumulativeShareByCommitterMonth,
		)
	}
}

func runInstructionTestGit(
	t *testing.T,
	repositoryDir string,
	extraEnvironment []string,
	args ...string,
) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", repositoryDir}, args...)...)
	command.Env = append(os.Environ(), extraEnvironment...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func commitEnvironment(timestamp string) []string {
	return []string{
		"GIT_AUTHOR_DATE=" + timestamp,
		"GIT_COMMITTER_DATE=" + timestamp,
	}
}

func writeInstructionTestFile(t *testing.T, repositoryDir, path, contents string) {
	t.Helper()
	fullPath := filepath.Join(repositoryDir, path)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func findInstructionFile(
	t *testing.T,
	files []instructionFile,
	path string,
) instructionFile {
	t.Helper()
	for _, file := range files {
		if file.Path == path {
			return file
		}
	}
	t.Fatalf("instruction file %q not found in %#v", path, files)
	return instructionFile{}
}
