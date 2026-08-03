package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	instructionCheckpointVersion = 1
	instructionScannerVersion    = "2026-07-31.1"
	instructionKindAgents        = "agents_md"
	instructionKindClaude        = "claude_md"
	instructionKindGemini        = "gemini_md"
	instructionKindGitHubCopilot = "github_copilot"
	instructionKindCursor        = "cursor_rules"
	instructionKindCline         = "cline_rules"
	instructionKindWindsurf      = "windsurf_rules"
	instructionKindContinue      = "continue_rules"
	agentsInstructionFile        = "AGENTS.md"
	claudeInstructionFile        = "CLAUDE.md"
	geminiInstructionFile        = "GEMINI.md"
	gitMaintenanceDisabled       = "maintenance.auto=false"
	gitAutomaticGCDisabled       = "gc.auto=0"
	gitCredentialHelperDisabled  = "credential.helper="
	gitInteractiveAuthDisabled   = "credential.interactive=never"
	gitAskPassDisabled           = "core.askPass=/usr/bin/false"
	gitNoTags                    = "--no-tags"
	defaultInstructionTimeout    = 10 * time.Minute
	instructionCheckpointMode    = 0o644
	bytesPerMiB                  = 1024 * 1024
	millisecondsPerSecond        = 1000
	instructionHistoryFieldCount = 3
	checkpointInitialBuffer      = 64 * 1024
	checkpointMaximumBuffer      = 64 * 1024 * 1024
	instructionHistoryFilter     = "blob:none"
)

type instructionOptions struct {
	Context          context.Context
	PackagesDir      string
	CommitsDir       string
	RepositoriesFile string
	ExcludeFile      string
	CheckpointPath   string
	UserAgent        string
	Workers          int
	Limit            int
	Candidates       string
	TempRoot         string
	CloneTimeout     time.Duration
	GitHubOnly       bool
	ReportOnly       bool
	historySemaphore chan struct{}
}

type instructionFile struct {
	Kind             string `json:"kind"`
	Path             string `json:"path"`
	AddedCommit      string `json:"added_commit,omitempty"`
	AddedAuthorAt    string `json:"added_author_at,omitempty"`
	AddedCommitterAt string `json:"added_committer_at,omitempty"`
	HistoryComplete  bool   `json:"history_complete"`
}

type instructionRepository struct {
	URL                string            `json:"url"`
	SourceHead         string            `json:"source_head,omitempty"`
	SourceAvailable    bool              `json:"source_available"`
	Ecosystems         []string          `json:"ecosystems,omitempty"`
	PackageCount       int64             `json:"package_count,omitempty"`
	DependentReposMax  int64             `json:"dependent_repos_max,omitempty"`
	PastYearCommitHint int64             `json:"past_year_commit_hint,omitempty"`
	Files              []instructionFile `json:"files,omitempty"`
	HistoryFetched     bool              `json:"history_fetched"`
	HistoryError       string            `json:"history_error,omitempty"`
	CloneBytes         int64             `json:"clone_bytes,omitempty"`
	CloneDurationMS    int64             `json:"clone_duration_ms,omitempty"`
	Error              string            `json:"error,omitempty"`
}

type instructionKindSummary struct {
	Repositories    int64   `json:"repositories"`
	RepositoryShare float64 `json:"repository_share"`
	Files           int64   `json:"files"`
}

type instructionSummary struct {
	RepositoriesWithFiles                     int64                             `json:"repositories_with_files"`
	RepositoryShare                           float64                           `json:"repository_share"`
	Files                                     int64                             `json:"files"`
	FilesWithCompleteHistory                  int64                             `json:"files_with_complete_history"`
	FilesWithAdditionDate                     int64                             `json:"files_with_addition_date"`
	RepositoriesHistoryFailed                 int64                             `json:"repositories_history_failed"`
	ByKind                                    map[string]instructionKindSummary `json:"by_kind"`
	AddedByCommitterMonth                     map[string]int64                  `json:"added_by_committer_month"`
	RepositoriesFirstAddedByCommitterMonth    map[string]int64                  `json:"repositories_first_added_by_committer_month"`
	RepositoriesCumulativeByCommitterMonth    map[string]int64                  `json:"repositories_cumulative_by_committer_month"`
	RepositoryCumulativeShareByCommitterMonth map[string]float64                `json:"repository_cumulative_share_by_committer_month"`
}

type instructionReport struct {
	GeneratedAt             string                  `json:"generated_at"`
	ScannerVersion          string                  `json:"scanner_version"`
	RepositoriesSelected    int64                   `json:"repositories_selected"`
	RepositoriesScanned     int64                   `json:"repositories_scanned"`
	RepositoriesUnavailable int64                   `json:"repositories_unavailable"`
	RepositoriesFailed      int64                   `json:"repositories_failed"`
	Repositories            []instructionRepository `json:"repositories,omitempty"`
	Summary                 instructionSummary      `json:"summary"`
}

type instructionCheckpointRecord struct {
	Version        int                   `json:"version"`
	ScannerVersion string                `json:"scanner_version"`
	Repository     instructionRepository `json:"repository"`
}

type instructionResult struct {
	Record instructionCheckpointRecord
	Err    error
}

func runInstructionCommand(
	options instructionOptions,
	summaryOnly bool,
	outputPath string,
) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	options.Context = ctx

	result, err := runInstructionMode(options)
	if err != nil {
		return err
	}
	if summaryOnly {
		result.Repositories = nil
	}
	return writeJSONReport(outputPath, result)
}

func runInstructionMode(options instructionOptions) (instructionReport, error) {
	if options.CheckpointPath == "" {
		return instructionReport{}, fmt.Errorf("instruction mode requires a checkpoint")
	}
	if options.Context == nil {
		options.Context = context.Background()
	}
	if options.Workers < 1 {
		options.Workers = 1
	}
	if options.TempRoot == "" {
		options.TempRoot = os.TempDir()
	}
	if options.CloneTimeout <= 0 {
		options.CloneTimeout = defaultInstructionTimeout
	}

	targets, targetURLs, err := prepareInstructionTargets(options)
	if err != nil {
		return instructionReport{}, err
	}
	options.historySemaphore = make(chan struct{}, 1)

	completed, err := loadInstructionCheckpoint(options.CheckpointPath)
	if err != nil {
		return instructionReport{}, err
	}
	discardIncompleteInstructionHistory(completed)
	refreshInstructionCheckpointMetadata(completed, targets)

	checkpointFile, err := os.OpenFile(
		options.CheckpointPath,
		os.O_CREATE|os.O_APPEND|os.O_WRONLY,
		instructionCheckpointMode,
	)
	if err != nil {
		return instructionReport{}, fmt.Errorf("open instruction checkpoint: %w", err)
	}
	defer func() {
		_ = checkpointFile.Close()
	}()
	checkpointWriter := bufio.NewWriter(checkpointFile)
	defer func() {
		_ = checkpointWriter.Flush()
	}()

	pending := make([]gitTarget, 0, len(targets))
	for _, target := range targets {
		if _, ok := completed[target.URL]; !ok {
			pending = append(pending, target)
		}
	}
	checkpointCompleted := len(targets) - len(pending)
	if options.ReportOnly {
		pending = nil
	}
	fmt.Fprintf(
		os.Stderr,
		"instructions selected=%d completed=%d pending=%d workers=%d\n",
		len(targets),
		checkpointCompleted,
		len(pending),
		options.Workers,
	)

	tasks := make(chan gitTarget)
	results := make(chan instructionResult)
	var workers sync.WaitGroup
	for range options.Workers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for target := range tasks {
				results <- scanInstructionTarget(target, options)
			}
		}()
	}
	go func() {
		for _, target := range pending {
			select {
			case tasks <- target:
			case <-options.Context.Done():
				close(tasks)
				workers.Wait()
				close(results)
				return
			}
		}
		close(tasks)
		workers.Wait()
		close(results)
	}()

	failures, err := collectInstructionResults(
		results,
		len(pending),
		options.Context,
		checkpointWriter,
		completed,
	)
	if err != nil {
		return instructionReport{}, err
	}
	if err := options.Context.Err(); err != nil {
		return instructionReport{}, err
	}

	records := make([]instructionCheckpointRecord, 0, len(completed)+len(failures))
	for repositoryURL, record := range completed {
		if targetURLs[repositoryURL] {
			records = append(records, record)
		}
	}
	records = append(records, failures...)
	return reportFromInstructionCheckpoint(records, len(targets)), nil
}

func prepareInstructionTargets(
	options instructionOptions,
) ([]gitTarget, map[string]bool, error) {
	targets, err := loadGitTargets(gitOptions{
		PackagesDir:      options.PackagesDir,
		CommitsDir:       options.CommitsDir,
		RepositoriesFile: options.RepositoriesFile,
		Candidates:       options.Candidates,
		GitHubOnly:       options.GitHubOnly,
	})
	if err != nil {
		return nil, nil, err
	}
	targets, err = excludeGitTargets(targets, options.ExcludeFile)
	if err != nil {
		return nil, nil, err
	}
	sortInstructionTargets(targets)
	if options.Limit > 0 && options.Limit < len(targets) {
		targets = targets[:options.Limit]
	}

	targetURLs := make(map[string]bool, len(targets))
	for _, target := range targets {
		targetURLs[target.URL] = true
	}
	return targets, targetURLs, nil
}

func collectInstructionResults(
	results <-chan instructionResult,
	pending int,
	ctx context.Context,
	checkpointWriter *bufio.Writer,
	completed map[string]instructionCheckpointRecord,
) ([]instructionCheckpointRecord, error) {
	processed := 0
	failures := make([]instructionCheckpointRecord, 0)
	for result := range results {
		processed++
		if result.Err != nil {
			if ctx.Err() != nil {
				continue
			}
			result.Record.Repository.Error = result.Err.Error()
			failures = append(failures, result.Record)
			fmt.Fprintf(
				os.Stderr,
				"[%d/%d] error %s: %v\n",
				processed,
				pending,
				result.Record.Repository.URL,
				result.Err,
			)
			continue
		}
		if err := appendInstructionCheckpoint(checkpointWriter, result.Record); err != nil {
			return nil, err
		}
		completed[result.Record.Repository.URL] = result.Record
		fmt.Fprintf(
			os.Stderr,
			"[%d/%d] %s files=%d history=%t clone=%.1fMiB time=%.1fs\n",
			processed,
			pending,
			result.Record.Repository.URL,
			len(result.Record.Repository.Files),
			result.Record.Repository.HistoryFetched,
			float64(result.Record.Repository.CloneBytes)/bytesPerMiB,
			float64(result.Record.Repository.CloneDurationMS)/millisecondsPerSecond,
		)
	}
	return failures, nil
}

func scanInstructionTarget(target gitTarget, options instructionOptions) instructionResult {
	item := instructionRepository{
		URL:                target.URL,
		SourceAvailable:    true,
		Ecosystems:         target.Ecosystems,
		PackageCount:       target.PackageCount,
		DependentReposMax:  target.DependentReposMax,
		PastYearCommitHint: target.PastYearCommitHint,
	}
	record := instructionCheckpointRecord{
		Version:        instructionCheckpointVersion,
		ScannerVersion: instructionScannerVersion,
		Repository:     item,
	}

	tempDir, err := os.MkdirTemp(options.TempRoot, "critical-ai-instructions-*")
	if err != nil {
		return instructionResult{Record: record, Err: fmt.Errorf("create temporary clone directory: %w", err)}
	}
	defer func() {
		_ = os.RemoveAll(tempDir)
	}()
	repositoryDir := filepath.Join(tempDir, "repository.git")

	cloneCtx, cancelClone := context.WithTimeout(options.Context, options.CloneTimeout)
	defer cancelClone()
	startedAt := time.Now()
	cloneOutput, err := runGitClone(
		cloneCtx,
		instructionCloneArgs(options, target.CloneURL, repositoryDir),
	)
	if err != nil {
		return instructionResult{
			Record: record,
			Err:    fmt.Errorf("clone: %w: %s", err, compactCommandOutput(cloneOutput)),
		}
	}

	head, err := instructionGitOutput(
		cloneCtx,
		repositoryDir,
		options.UserAgent,
		"rev-parse",
		"HEAD",
	)
	if err != nil {
		return instructionResult{Record: record, Err: err}
	}
	record.Repository.SourceHead = strings.TrimSpace(head)

	files, err := currentInstructionFiles(cloneCtx, repositoryDir, options.UserAgent)
	if err != nil {
		return instructionResult{Record: record, Err: err}
	}
	record.Repository.Files = files
	cancelClone()

	if len(files) > 0 {
		if err := collectInstructionHistory(
			options.Context,
			repositoryDir,
			options.UserAgent,
			options.CloneTimeout,
			options.historySemaphore,
			&record.Repository,
		); err != nil {
			return instructionResult{Record: record, Err: err}
		}
	}

	record.Repository.CloneDurationMS = time.Since(startedAt).Milliseconds()
	record.Repository.CloneBytes, _ = directorySize(repositoryDir)
	return instructionResult{Record: record}
}

func sortInstructionTargets(targets []gitTarget) {
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].PastYearCommitHint != targets[j].PastYearCommitHint {
			return targets[i].PastYearCommitHint < targets[j].PastYearCommitHint
		}
		return targets[i].URL < targets[j].URL
	})
}

func collectInstructionHistory(
	ctx context.Context,
	repositoryDir, userAgent string,
	timeout time.Duration,
	semaphore chan struct{},
	repository *instructionRepository,
) error {
	historyCtx, release, err := instructionHistoryContext(ctx, semaphore, timeout)
	if err != nil {
		return err
	}
	defer release()

	historyOutput, historyErr := instructionGitOutput(
		historyCtx,
		repositoryDir,
		userAgent,
		instructionHistoryFetchArgs()...,
	)
	switch {
	case historyErr == nil:
		repository.HistoryFetched = true
		populateInstructionHistory(historyCtx, repositoryDir, userAgent, repository)
	case historyCtx.Err() != nil:
		return historyCtx.Err()
	case !fileExists(filepath.Join(repositoryDir, "shallow")):
		repository.HistoryFetched = true
		populateInstructionHistory(historyCtx, repositoryDir, userAgent, repository)
	default:
		repository.HistoryError = compactCommandOutput(historyOutput)
		if repository.HistoryError == "" {
			repository.HistoryError = historyErr.Error()
		}
	}
	return nil
}

func instructionHistoryContext(
	ctx context.Context,
	semaphore chan struct{},
	timeout time.Duration,
) (context.Context, func(), error) {
	if semaphore != nil {
		select {
		case semaphore <- struct{}{}:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}

	historyCtx, cancel := context.WithTimeout(ctx, timeout)
	release := func() {
		cancel()
		if semaphore != nil {
			<-semaphore
		}
	}
	return historyCtx, release, nil
}

func instructionHistoryFetchArgs() []string {
	return []string{
		"fetch",
		"--unshallow",
		gitNoTags,
		"--filter=" + instructionHistoryFilter,
		"origin",
	}
}

func instructionCloneArgs(options instructionOptions, cloneURL, repositoryDir string) []string {
	return []string{
		"-c", gitMaintenanceDisabled,
		"-c", gitAutomaticGCDisabled,
		"-c", gitCredentialHelperDisabled,
		"-c", gitInteractiveAuthDisabled,
		"-c", gitAskPassDisabled,
		"-c", "http.userAgent=" + options.UserAgent,
		"clone",
		"--bare",
		"--single-branch",
		gitNoTags,
		"--filter=blob:none",
		"--depth=1",
		cloneURL,
		repositoryDir,
	}
}

func instructionGitOutput(
	ctx context.Context,
	repositoryDir, userAgent string,
	args ...string,
) (string, error) {
	commandArgs := []string{
		"-c", gitMaintenanceDisabled,
		"-c", gitAutomaticGCDisabled,
		"-c", gitCredentialHelperDisabled,
		"-c", gitInteractiveAuthDisabled,
		"-c", gitAskPassDisabled,
		"-c", "http.userAgent=" + userAgent,
		"-C", repositoryDir,
	}
	commandArgs = append(commandArgs, args...)
	command := exec.CommandContext(ctx, "git", commandArgs...)
	command.Env = append(
		os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=/usr/bin/false",
		"SSH_ASKPASS=/usr/bin/false",
		"GCM_INTERACTIVE=Never",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf(
			"git %s: %w: %s",
			args[0],
			err,
			compactCommandOutput(string(output)),
		)
	}
	return string(output), nil
}

func currentInstructionFiles(
	ctx context.Context,
	repositoryDir, userAgent string,
) ([]instructionFile, error) {
	output, err := instructionGitOutput(
		ctx,
		repositoryDir,
		userAgent,
		"ls-tree",
		"-r",
		"-z",
		"--name-only",
		"HEAD",
	)
	if err != nil {
		return nil, err
	}

	files := make([]instructionFile, 0)
	for _, path := range strings.Split(output, "\x00") {
		if path == "" {
			continue
		}
		kind, ok := classifyInstructionFile(path)
		if !ok {
			continue
		}
		files = append(files, instructionFile{Kind: kind, Path: path})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Kind != files[j].Kind {
			return files[i].Kind < files[j].Kind
		}
		return files[i].Path < files[j].Path
	})
	return files, nil
}

func classifyInstructionFile(path string) (string, bool) {
	base := filepath.Base(path)
	switch base {
	case agentsInstructionFile:
		return instructionKindAgents, true
	case claudeInstructionFile:
		return instructionKindClaude, true
	case geminiInstructionFile:
		return instructionKindGemini, true
	}

	switch {
	case path == ".github/copilot-instructions.md":
		return instructionKindGitHubCopilot, true
	case strings.HasPrefix(path, ".github/instructions/") &&
		strings.HasSuffix(path, ".instructions.md"):
		return instructionKindGitHubCopilot, true
	case path == ".cursorrules":
		return instructionKindCursor, true
	case ruleFileInAnyDirectory(path, ".cursor/rules", ".mdc"):
		return instructionKindCursor, true
	case path == ".clinerules":
		return instructionKindCline, true
	case ruleFileAtRoot(path, ".clinerules", ".md", ".txt"):
		return instructionKindCline, true
	case path == ".windsurfrules":
		return instructionKindWindsurf, true
	case ruleFileInAnyDirectory(path, ".windsurf/rules", ".md"):
		return instructionKindWindsurf, true
	case ruleFileAtRoot(path, ".continue/rules", ".md"):
		return instructionKindContinue, true
	default:
		return "", false
	}
}

func ruleFileAtRoot(path, directory string, suffixes ...string) bool {
	if !strings.HasPrefix(path, directory+"/") {
		return false
	}
	return hasAnySuffix(path, suffixes)
}

func ruleFileInAnyDirectory(path, directory string, suffixes ...string) bool {
	if !strings.Contains("/"+path, "/"+directory+"/") {
		return false
	}
	return hasAnySuffix(path, suffixes)
}

func hasAnySuffix(path string, suffixes []string) bool {
	for _, suffix := range suffixes {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

func populateInstructionHistory(
	ctx context.Context,
	repositoryDir, userAgent string,
	repository *instructionRepository,
) {
	var historyErrors []string
	for index := range repository.Files {
		file := &repository.Files[index]
		commit, authorAt, committerAt, err := findInstructionAddition(
			ctx,
			repositoryDir,
			userAgent,
			file.Path,
		)
		if err != nil {
			historyErrors = append(historyErrors, file.Path+": "+err.Error())
			continue
		}
		file.AddedCommit = commit
		file.AddedAuthorAt = authorAt
		file.AddedCommitterAt = committerAt
		file.HistoryComplete = true
	}
	if len(historyErrors) > 0 {
		repository.HistoryError = strings.Join(historyErrors, "; ")
	}
}

func findInstructionAddition(
	ctx context.Context,
	repositoryDir, userAgent, path string,
) (string, string, string, error) {
	output, err := instructionGitOutput(
		ctx,
		repositoryDir,
		userAgent,
		"log",
		"--find-renames",
		"--diff-filter=A",
		"--format=%H%x09%aI%x09%cI",
		"HEAD",
		"--",
		path,
	)
	if err != nil {
		return "", "", "", err
	}
	if commit, authorAt, committerAt, ok := parseOldestInstructionAddition(output); ok {
		direct, err := commitAddsInstructionPath(
			ctx,
			repositoryDir,
			userAgent,
			commit,
			path,
		)
		if err != nil {
			return "", "", "", err
		}
		if direct {
			return commit, authorAt, committerAt, nil
		}
	}

	output, err = instructionGitOutput(
		ctx,
		repositoryDir,
		userAgent,
		"log",
		"--follow",
		"--diff-filter=A",
		"--format=%H%x09%aI%x09%cI",
		"HEAD",
		"--",
		path,
	)
	if err != nil {
		return "", "", "", err
	}
	if commit, authorAt, committerAt, ok := parseOldestInstructionAddition(output); ok {
		return commit, authorAt, committerAt, nil
	}
	return "", "", "", fmt.Errorf("no addition commit found")
}

func commitAddsInstructionPath(
	ctx context.Context,
	repositoryDir, userAgent, commit, path string,
) (bool, error) {
	output, err := instructionGitOutput(
		ctx,
		repositoryDir,
		userAgent,
		"diff-tree",
		"--root",
		"--no-commit-id",
		"--name-status",
		"-r",
		"-z",
		"-M",
		commit,
	)
	if err != nil {
		return false, err
	}

	fields := strings.Split(strings.TrimSuffix(output, "\x00"), "\x00")
	for index := 0; index < len(fields); {
		status := fields[index]
		index++
		if status == "" {
			continue
		}
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			if index+1 >= len(fields) {
				return false, fmt.Errorf("malformed rename status for commit %s", commit)
			}
			newPath := fields[index+1]
			index += 2
			if newPath == path {
				return false, nil
			}
			continue
		}
		if index >= len(fields) {
			return false, fmt.Errorf("malformed path status for commit %s", commit)
		}
		changedPath := fields[index]
		index++
		if status == "A" && changedPath == path {
			return true, nil
		}
	}
	return false, nil
}

func parseOldestInstructionAddition(output string) (string, string, string, bool) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for index := len(lines) - 1; index >= 0; index-- {
		fields := strings.Split(lines[index], "\t")
		if len(fields) != instructionHistoryFieldCount {
			continue
		}
		return fields[0], normalizeGitTime(fields[1]), normalizeGitTime(fields[2]), true
	}
	return "", "", "", false
}

func normalizeGitTime(value string) string {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	return parsed.UTC().Format(time.RFC3339)
}

func loadInstructionCheckpoint(path string) (map[string]instructionCheckpointRecord, error) {
	records := map[string]instructionCheckpointRecord{}
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return records, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open instruction checkpoint: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, checkpointInitialBuffer), checkpointMaximumBuffer)
	line := 0
	for scanner.Scan() {
		line++
		var record instructionCheckpointRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return nil, fmt.Errorf("decode instruction checkpoint line %d: %w", line, err)
		}
		if record.Version != instructionCheckpointVersion {
			return nil, fmt.Errorf(
				"instruction checkpoint line %d uses version %d, want %d",
				line,
				record.Version,
				instructionCheckpointVersion,
			)
		}
		if record.ScannerVersion != instructionScannerVersion {
			return nil, fmt.Errorf("instruction checkpoint scanner version does not match current scanner")
		}
		records[record.Repository.URL] = record
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read instruction checkpoint: %w", err)
	}
	return records, nil
}

func appendInstructionCheckpoint(
	writer *bufio.Writer,
	record instructionCheckpointRecord,
) error {
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode instruction checkpoint: %w", err)
	}
	if _, err := writer.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write instruction checkpoint: %w", err)
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("flush instruction checkpoint: %w", err)
	}
	return nil
}

func refreshInstructionCheckpointMetadata(
	records map[string]instructionCheckpointRecord,
	targets []gitTarget,
) {
	for _, target := range targets {
		record, ok := records[target.URL]
		if !ok {
			continue
		}
		record.Repository.Ecosystems = target.Ecosystems
		record.Repository.PackageCount = target.PackageCount
		record.Repository.DependentReposMax = target.DependentReposMax
		record.Repository.PastYearCommitHint = target.PastYearCommitHint
		records[target.URL] = record
	}
}

func discardIncompleteInstructionHistory(
	records map[string]instructionCheckpointRecord,
) {
	for repositoryURL, record := range records {
		if len(record.Repository.Files) > 0 &&
			record.Repository.HistoryError != "" {
			delete(records, repositoryURL)
		}
	}
}

func reportFromInstructionCheckpoint(
	records []instructionCheckpointRecord,
	selected int,
) instructionReport {
	repositories := make([]instructionRepository, 0, len(records))
	for _, record := range records {
		repositories = append(repositories, record.Repository)
	}
	sort.Slice(repositories, func(i, j int) bool {
		return repositories[i].URL < repositories[j].URL
	})

	report := instructionReport{
		GeneratedAt:          time.Now().UTC().Format(time.RFC3339),
		ScannerVersion:       instructionScannerVersion,
		RepositoriesSelected: int64(selected),
		Repositories:         repositories,
	}
	for _, repository := range repositories {
		switch {
		case repository.Error != "":
			report.RepositoriesFailed++
		case !repository.SourceAvailable:
			report.RepositoriesUnavailable++
		default:
			report.RepositoriesScanned++
		}
	}
	report.Summary = summarizeInstructionRepositories(repositories, report.RepositoriesScanned)
	return report
}

func summarizeInstructionRepositories(
	repositories []instructionRepository,
	scanned int64,
) instructionSummary {
	summary := instructionSummary{
		ByKind:                                    map[string]instructionKindSummary{},
		AddedByCommitterMonth:                     map[string]int64{},
		RepositoriesFirstAddedByCommitterMonth:    map[string]int64{},
		RepositoriesCumulativeByCommitterMonth:    map[string]int64{},
		RepositoryCumulativeShareByCommitterMonth: map[string]float64{},
	}
	kindRepositories := map[string]map[string]bool{}
	for _, repository := range repositories {
		if repository.Error != "" || !repository.SourceAvailable {
			continue
		}
		if len(repository.Files) > 0 {
			summary.RepositoriesWithFiles++
		}
		if repository.HistoryError != "" {
			summary.RepositoriesHistoryFailed++
		}
		var firstAddedAt time.Time
		for _, file := range repository.Files {
			summary.Files++
			kindSummary := summary.ByKind[file.Kind]
			kindSummary.Files++
			summary.ByKind[file.Kind] = kindSummary
			if kindRepositories[file.Kind] == nil {
				kindRepositories[file.Kind] = map[string]bool{}
			}
			kindRepositories[file.Kind][repository.URL] = true
			if file.HistoryComplete {
				summary.FilesWithCompleteHistory++
			}
			if file.AddedCommitterAt == "" {
				continue
			}
			summary.FilesWithAdditionDate++
			addedAt, err := time.Parse(time.RFC3339Nano, file.AddedCommitterAt)
			if err == nil {
				summary.AddedByCommitterMonth[addedAt.UTC().Format("2006-01")]++
				if firstAddedAt.IsZero() || addedAt.Before(firstAddedAt) {
					firstAddedAt = addedAt
				}
			}
		}
		if !firstAddedAt.IsZero() {
			month := firstAddedAt.UTC().Format("2006-01")
			summary.RepositoriesFirstAddedByCommitterMonth[month]++
		}
	}
	summary.RepositoryShare = ratio64(summary.RepositoriesWithFiles, scanned)
	for kind, repositoryURLs := range kindRepositories {
		kindSummary := summary.ByKind[kind]
		kindSummary.Repositories = int64(len(repositoryURLs))
		kindSummary.RepositoryShare = ratio64(kindSummary.Repositories, scanned)
		summary.ByKind[kind] = kindSummary
	}
	addInstructionRepositoryCumulativeSummary(&summary, scanned)
	return summary
}

func addInstructionRepositoryCumulativeSummary(
	summary *instructionSummary,
	scanned int64,
) {
	months := make([]string, 0, len(summary.RepositoriesFirstAddedByCommitterMonth))
	for month := range summary.RepositoriesFirstAddedByCommitterMonth {
		months = append(months, month)
	}
	sort.Strings(months)

	var cumulative int64
	for _, month := range months {
		cumulative += summary.RepositoriesFirstAddedByCommitterMonth[month]
		summary.RepositoriesCumulativeByCommitterMonth[month] = cumulative
		summary.RepositoryCumulativeShareByCommitterMonth[month] = ratio64(cumulative, scanned)
	}
}

func ratio64(numerator, denominator int64) float64 {
	if denominator == 0 {
		return 0
	}
	return float64(numerator) / float64(denominator)
}
