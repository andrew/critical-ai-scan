package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const gitCheckpointVersion = 1

type gitOptions struct {
	PackagesDir      string
	CommitsDir       string
	RepositoriesFile string
	ExcludeFile      string
	CheckpointPath   string
	FromRaw          string
	ToRaw            string
	UserAgent        string
	Workers          int
	Limit            int
	Candidates       string
	TempRoot         string
	CloneFilter      string
	CloneTimeout     time.Duration
	IncludeMerges    bool
	LowMentions      bool
	GitHubOnly       bool
	ReportOnly       bool
}

type gitTarget struct {
	URL                string
	CloneURL           string
	Ecosystems         []string
	PackageCount       int64
	DependentReposMax  int64
	PastYearCommitHint int64
}

type gitCheckpointRecord struct {
	Version         int                        `json:"version"`
	DetectorVersion string                     `json:"detector_version"`
	From            string                     `json:"from"`
	To              string                     `json:"to"`
	IncludeMerges   bool                       `json:"include_merges"`
	LowMentions     bool                       `json:"low_mentions"`
	Repository      streamRepository           `json:"repository"`
	Months          map[string]periodAggregate `json:"months"`
	Findings        []markedCommit             `json:"findings,omitempty"`
}

type gitResult struct {
	Record gitCheckpointRecord
	Err    error
}

func runGitMode(options gitOptions) (streamReport, error) {
	if options.CheckpointPath == "" {
		return streamReport{}, fmt.Errorf("git mode requires a checkpoint")
	}
	from, err := time.Parse(time.RFC3339, options.FromRaw)
	if err != nil {
		return streamReport{}, fmt.Errorf("parse from: %w", err)
	}
	to, err := time.Parse(time.RFC3339, options.ToRaw)
	if err != nil {
		return streamReport{}, fmt.Errorf("parse to: %w", err)
	}
	if options.Workers < 1 {
		options.Workers = 1
	}
	if options.TempRoot == "" {
		options.TempRoot = os.TempDir()
	}
	if options.CloneFilter == "" {
		options.CloneFilter = "tree:0"
	}
	if options.CloneTimeout <= 0 {
		options.CloneTimeout = 10 * time.Minute
	}

	targets, err := loadGitTargets(options)
	if err != nil {
		return streamReport{}, err
	}
	discoveredTargets := len(targets)
	targets, err = excludeGitTargets(targets, options.ExcludeFile)
	if err != nil {
		return streamReport{}, err
	}
	if options.Limit > 0 && options.Limit < len(targets) {
		targets = targets[:options.Limit]
	}
	targetURLs := make(map[string]bool, len(targets))
	for _, target := range targets {
		targetURLs[target.URL] = true
	}

	completed, err := loadGitCheckpoint(
		options.CheckpointPath,
		from,
		to,
		options.IncludeMerges,
		options.LowMentions,
	)
	if err != nil {
		return streamReport{}, err
	}
	refreshGitCheckpointMetadata(completed, targets)

	checkpointFile, err := os.OpenFile(options.CheckpointPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return streamReport{}, fmt.Errorf("open git checkpoint: %w", err)
	}
	defer checkpointFile.Close()
	checkpointWriter := bufio.NewWriter(checkpointFile)
	defer checkpointWriter.Flush()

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
		"git discovered=%d selected=%d completed=%d pending=%d workers=%d\n",
		discoveredTargets,
		len(targets),
		checkpointCompleted,
		len(pending),
		options.Workers,
	)

	tasks := make(chan gitTarget)
	results := make(chan gitResult)
	var workers sync.WaitGroup
	for range options.Workers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for target := range tasks {
				results <- scanGitTarget(target, options, from, to)
			}
		}()
	}
	go func() {
		for _, target := range pending {
			tasks <- target
		}
		close(tasks)
		workers.Wait()
		close(results)
	}()

	processed := 0
	failures := make([]gitCheckpointRecord, 0)
	for result := range results {
		processed++
		if result.Err != nil {
			result.Record.Repository.Error = result.Err.Error()
			failures = append(failures, result.Record)
			fmt.Fprintf(
				os.Stderr,
				"[%d/%d] error %s: %v\n",
				processed,
				len(pending),
				result.Record.Repository.URL,
				result.Err,
			)
			continue
		}
		if err := appendGitCheckpoint(checkpointWriter, result.Record); err != nil {
			return streamReport{}, err
		}
		completed[result.Record.Repository.URL] = result.Record
		fmt.Fprintf(
			os.Stderr,
			"[%d/%d] %s commits=%d marked=%d redmonk=%d clone=%.1fMiB time=%.1fs\n",
			processed,
			len(pending),
			result.Record.Repository.URL,
			result.Record.Repository.Summary.Commits,
			result.Record.Repository.Summary.Marked,
			result.Record.Repository.Summary.RedMonkCompatible,
			float64(result.Record.Repository.CloneBytes)/(1024*1024),
			float64(result.Record.Repository.CloneDurationMS)/1000,
		)
	}

	records := make([]gitCheckpointRecord, 0, len(completed)+len(failures))
	for repositoryURL, record := range completed {
		if targetURLs[repositoryURL] {
			records = append(records, record)
		}
	}
	records = append(records, failures...)
	return reportFromGitCheckpoint(records, from, to), nil
}

func excludeGitTargets(targets []gitTarget, path string) ([]gitTarget, error) {
	if path == "" {
		return targets, nil
	}
	urls, err := readRepositoryList(path)
	if err != nil {
		return nil, fmt.Errorf("read git exclusion list: %w", err)
	}
	excluded := make(map[string]bool, len(urls))
	for _, repositoryURL := range urls {
		excluded[repositoryURL] = true
	}
	filtered := make([]gitTarget, 0, len(targets))
	for _, target := range targets {
		if !excluded[target.URL] {
			filtered = append(filtered, target)
		}
	}
	return filtered, nil
}

func loadGitTargets(options gitOptions) ([]gitTarget, error) {
	if options.RepositoriesFile != "" {
		urls, err := readRepositoryList(options.RepositoriesFile)
		if err != nil {
			return nil, err
		}
		targets := make([]gitTarget, 0, len(urls))
		for _, repositoryURL := range urls {
			if options.GitHubOnly && !strings.HasPrefix(repositoryURL, "https://github.com/") {
				continue
			}
			targets = append(targets, gitTarget{
				URL:      repositoryURL,
				CloneURL: gitCloneURL(repositoryURL),
			})
		}
		return targets, nil
	}

	if options.PackagesDir == "" {
		return nil, fmt.Errorf("git mode requires a repository list or package cache")
	}
	repositories, err := loadPackages(options.PackagesDir)
	if err != nil {
		return nil, err
	}
	if options.CommitsDir != "" {
		if _, _, err := loadCommits(options.CommitsDir, repositories); err != nil {
			return nil, err
		}
	}

	targets := make([]gitTarget, 0, len(repositories))
	for _, repository := range repositories {
		if options.GitHubOnly && !strings.HasPrefix(repository.URL, "https://github.com/") {
			continue
		}
		switch options.Candidates {
		case "", "active":
			if !repository.CommitData || repository.PastYearCommits == 0 {
				continue
			}
		case "all":
		default:
			return nil, fmt.Errorf("unknown git candidate set %q", options.Candidates)
		}
		targets = append(targets, gitTarget{
			URL:                repository.URL,
			CloneURL:           gitCloneURL(repository.URL),
			Ecosystems:         sortedKeys(repository.Ecosystems),
			PackageCount:       repository.PackageCount,
			DependentReposMax:  repository.DependentReposMax,
			PastYearCommitHint: repository.PastYearCommits,
		})
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].PastYearCommitHint != targets[j].PastYearCommitHint {
			return targets[i].PastYearCommitHint > targets[j].PastYearCommitHint
		}
		return targets[i].URL < targets[j].URL
	})
	return targets, nil
}

func gitCloneURL(repositoryURL string) string {
	if strings.HasPrefix(repositoryURL, "https://github.com/") ||
		strings.HasPrefix(repositoryURL, "https://gitlab.com/") ||
		strings.HasPrefix(repositoryURL, "https://codeberg.org/") {
		return strings.TrimSuffix(repositoryURL, ".git") + ".git"
	}
	return repositoryURL
}

func scanGitTarget(target gitTarget, options gitOptions, from, to time.Time) gitResult {
	item := streamRepository{
		URL:                target.URL,
		Source:             "git",
		SourceAvailable:    true,
		Ecosystems:         target.Ecosystems,
		PackageCount:       target.PackageCount,
		DependentReposMax:  target.DependentReposMax,
		PastYearCommitHint: target.PastYearCommitHint,
	}
	record := gitCheckpointRecord{
		Version:         gitCheckpointVersion,
		DetectorVersion: detectorVersion,
		From:            from.Format(time.RFC3339),
		To:              to.Format(time.RFC3339),
		IncludeMerges:   options.IncludeMerges,
		LowMentions:     options.LowMentions,
		Repository:      item,
		Months:          map[string]periodAggregate{},
	}

	tempDir, err := os.MkdirTemp(options.TempRoot, "critical-ai-git-*")
	if err != nil {
		return gitResult{Record: record, Err: fmt.Errorf("create temporary clone directory: %w", err)}
	}
	defer os.RemoveAll(tempDir)
	repositoryDir := filepath.Join(tempDir, "repository.git")

	ctx, cancel := context.WithTimeout(context.Background(), options.CloneTimeout)
	defer cancel()
	startedAt := time.Now()
	shallowSince := from.Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	args := gitCloneArgs(
		options,
		target.CloneURL,
		repositoryDir,
		shallowSince,
	)
	cloneOutput, err := runGitClone(ctx, args)
	if err != nil && strings.Contains(cloneOutput, "error processing shallow info") {
		if removeErr := os.RemoveAll(repositoryDir); removeErr != nil {
			return gitResult{
				Record: record,
				Err:    fmt.Errorf("remove failed shallow clone: %w", removeErr),
			}
		}
		record.Repository.CloneFallback = "filtered_full_history"
		args = gitCloneArgs(options, target.CloneURL, repositoryDir, "")
		cloneOutput, err = runGitClone(ctx, args)
	}
	if err != nil {
		return gitResult{
			Record: record,
			Err:    fmt.Errorf("clone: %w: %s", err, compactCommandOutput(cloneOutput)),
		}
	}
	record.Repository.CloneDurationMS = time.Since(startedAt).Milliseconds()
	record.Repository.FilterApplied = !strings.Contains(
		strings.ToLower(cloneOutput),
		"filtering not recognized by server",
	)
	record.Repository.Shallow = fileExists(filepath.Join(repositoryDir, "shallow"))

	head, err := gitOutput(ctx, repositoryDir, "rev-parse", "HEAD")
	if err != nil {
		return gitResult{Record: record, Err: err}
	}
	record.Repository.SourceHead = strings.TrimSpace(head)

	findings, summary, months, oldest, newest, err := scanGitHistory(
		ctx,
		repositoryDir,
		target.URL,
		from,
		to,
		options.IncludeMerges,
		options.LowMentions,
	)
	if err != nil {
		return gitResult{Record: record, Err: err}
	}
	record.Repository.Summary = summary
	record.Repository.OldestCommitterAt = oldest
	record.Repository.NewestCommitterAt = newest
	record.Months = months
	record.Findings = findings
	record.Repository.CloneBytes, _ = directorySize(repositoryDir)
	return gitResult{Record: record}
}

func gitCloneArgs(options gitOptions, cloneURL, repositoryDir, shallowSince string) []string {
	args := []string{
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
		"--filter=" + options.CloneFilter,
	}
	if shallowSince != "" {
		args = append(args, "--shallow-since="+shallowSince)
	}
	return append(args, cloneURL, repositoryDir)
}

func runGitClone(ctx context.Context, args []string) (string, error) {
	command := exec.CommandContext(ctx, "git", args...)
	command.Env = append(
		os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=/usr/bin/false",
		"SSH_ASKPASS=/usr/bin/false",
		"GCM_INTERACTIVE=Never",
	)
	var cloneOutput bytes.Buffer
	command.Stdout = &cloneOutput
	command.Stderr = &cloneOutput
	err := command.Run()
	return cloneOutput.String(), err
}

func scanGitHistory(ctx context.Context, repositoryDir, repositoryURL string, from, to time.Time, includeMerges, lowMentions bool) ([]markedCommit, periodAggregate, map[string]periodAggregate, string, string, error) {
	args := []string{
		"-C", repositoryDir,
		"log",
		"--since=" + from.UTC().Format(time.RFC3339),
		"--until=" + to.UTC().Format(time.RFC3339),
		"--format=format:%H%x00%P%x00%aI%x00%cI%x00%an%x00%ae%x00%cn%x00%ce%x00%B%x00",
	}
	if !includeMerges {
		args = append(args, "--no-merges")
	}
	args = append(args, "HEAD")

	command := exec.CommandContext(ctx, "git", args...)
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, periodAggregate{}, nil, "", "", fmt.Errorf("open git log: %w", err)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		return nil, periodAggregate{}, nil, "", "", fmt.Errorf("start git log: %w", err)
	}

	findings, summary, months, oldest, newest, scanErr := scanGitLog(
		stdout,
		repositoryURL,
		from,
		to,
		lowMentions,
	)
	waitErr := command.Wait()
	if scanErr != nil {
		return nil, summary, months, oldest, newest, scanErr
	}
	if waitErr != nil {
		return nil, summary, months, oldest, newest, fmt.Errorf(
			"git log: %w: %s",
			waitErr,
			compactCommandOutput(stderr.String()),
		)
	}
	return findings, summary, months, oldest, newest, nil
}

func scanGitLog(reader io.Reader, repositoryURL string, from, to time.Time, lowMentions bool) ([]markedCommit, periodAggregate, map[string]periodAggregate, string, string, error) {
	input := bufio.NewReaderSize(reader, 256*1024)
	var findings []markedCommit
	summary := periodAggregate{}
	months := map[string]periodAggregate{}
	var oldest time.Time
	var newest time.Time

	for {
		commit, err := readGitCommit(input)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return findings, summary, months, formatOptionalTime(oldest), formatOptionalTime(newest), err
		}
		timestamp, err := time.Parse(time.RFC3339Nano, commit.Timestamp)
		if err != nil {
			continue
		}
		if timestamp.Before(from) || timestamp.After(to) {
			continue
		}
		if oldest.IsZero() || timestamp.Before(oldest) {
			oldest = timestamp
		}
		if newest.IsZero() || timestamp.After(newest) {
			newest = timestamp
		}

		scanned := scanOneAPICommitWithOptions(commit, lowMentions)
		addScannedCommit(&summary, scanned)
		month := timestamp.UTC().Format("2006-01")
		monthSummary := months[month]
		addScannedCommit(&monthSummary, scanned)
		months[month] = monthSummary
		if scanned.Autonomous || scanned.Assisted {
			findings = append(findings, markedCommit{
				Repository: repositoryURL,
				SHA:        commit.SHA,
				Timestamp:  timestamp.UTC().Format(time.RFC3339),
				Autonomous: scanned.Autonomous,
				Assisted:   scanned.Assisted,
				Findings:   scanned.Findings,
			})
		}
	}

	finalizePeriod(&summary)
	for month, monthSummary := range months {
		finalizePeriod(&monthSummary)
		months[month] = monthSummary
	}
	return findings, summary, months, formatOptionalTime(oldest), formatOptionalTime(newest), nil
}

func readGitCommit(reader *bufio.Reader) (apiCommit, error) {
	fields := make([]string, 9)
	for index := range fields {
		field, err := reader.ReadString(0)
		if err != nil {
			if index == 0 && errors.Is(err, io.EOF) && field == "" {
				return apiCommit{}, io.EOF
			}
			return apiCommit{}, fmt.Errorf("read git log field %d: %w", index, err)
		}
		fields[index] = strings.TrimSuffix(field, "\x00")
	}
	sha := strings.TrimLeft(fields[0], "\r\n")
	parents := strings.Fields(fields[1])
	return apiCommit{
		SHA:       sha,
		Author:    fmt.Sprintf("%s <%s>", fields[4], fields[5]),
		Committer: fmt.Sprintf("%s <%s>", fields[6], fields[7]),
		Timestamp: fields[3],
		Message:   fields[8],
		Merge:     len(parents) > 1,
	}, nil
}

func gitOutput(ctx context.Context, repositoryDir string, args ...string) (string, error) {
	commandArgs := append([]string{"-C", repositoryDir}, args...)
	command := exec.CommandContext(ctx, "git", commandArgs...)
	output, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, compactCommandOutput(string(output)))
	}
	return string(output), nil
}

func compactCommandOutput(output string) string {
	output = strings.Join(strings.Fields(output), " ")
	if len(output) > 1000 {
		return output[:1000] + "..."
	}
	return output
}

func directorySize(root string) (int64, error) {
	var size int64
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		size += info.Size()
		return nil
	})
	return size, err
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func formatOptionalTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func loadGitCheckpoint(path string, from, to time.Time, includeMerges, lowMentions bool) (map[string]gitCheckpointRecord, error) {
	records := map[string]gitCheckpointRecord{}
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return records, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open git checkpoint: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		var record gitCheckpointRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return nil, fmt.Errorf("decode git checkpoint line %d: %w", line, err)
		}
		if record.Version != gitCheckpointVersion {
			return nil, fmt.Errorf("git checkpoint line %d uses version %d, want %d", line, record.Version, gitCheckpointVersion)
		}
		if record.DetectorVersion != detectorVersion {
			return nil, fmt.Errorf("git checkpoint detector version does not match current detector")
		}
		if record.From != from.Format(time.RFC3339) || record.To != to.Format(time.RFC3339) {
			return nil, fmt.Errorf("git checkpoint date range does not match requested range")
		}
		if record.IncludeMerges != includeMerges || record.LowMentions != lowMentions {
			return nil, fmt.Errorf("git checkpoint scan settings do not match requested settings")
		}
		records[record.Repository.URL] = record
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read git checkpoint: %w", err)
	}
	return records, nil
}

func appendGitCheckpoint(writer *bufio.Writer, record gitCheckpointRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode git checkpoint: %w", err)
	}
	if _, err := writer.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write git checkpoint: %w", err)
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("flush git checkpoint: %w", err)
	}
	return nil
}

func refreshGitCheckpointMetadata(records map[string]gitCheckpointRecord, targets []gitTarget) {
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

func reportFromGitCheckpoint(records []gitCheckpointRecord, from, to time.Time) streamReport {
	apiRecords := make([]checkpointRecord, 0, len(records))
	for _, record := range records {
		apiRecords = append(apiRecords, checkpointRecord{
			Repository: record.Repository,
			Months:     record.Months,
			Findings:   record.Findings,
		})
	}
	return reportFromCheckpoint(apiRecords, from, to)
}
