package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"
)

const (
	checkpointVersion = 4
	detectorVersion   = "chaoss/disclosure@8c01a4374f52696a0a9aae8c55dd6ab2df71250c"
)

type bulkOptions struct {
	PackagesDir    string
	CommitsDir     string
	CheckpointPath string
	FromRaw        string
	ToRaw          string
	UserAgent      string
	Workers        int
	RequestSpacing time.Duration
	IncludeMerges  bool
	LowMentions    bool
}

type bulkTarget struct {
	URL                string
	CommitsURL         string
	SourceLastSyncedAt string
	Aliases            []string
	Ecosystems         []string
	PackageCount       int64
	DependentReposMax  int64
}

type checkpointRecord struct {
	Version            int                        `json:"version"`
	DetectorVersion    string                     `json:"detector_version"`
	From               string                     `json:"from"`
	To                 string                     `json:"to"`
	SourceLastSyncedAt string                     `json:"source_last_synced_at"`
	IncludeMerges      bool                       `json:"include_merges"`
	LowMentions        bool                       `json:"low_mentions"`
	Repository         streamRepository           `json:"repository"`
	Months             map[string]periodAggregate `json:"months"`
	Findings           []markedCommit             `json:"findings,omitempty"`
}

type bulkResult struct {
	Record checkpointRecord
	Err    error
}

type rateLimitedTransport struct {
	Base    http.RoundTripper
	Spacing time.Duration
	mu      sync.Mutex
	next    time.Time
}

func (transport *rateLimitedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if transport.Spacing > 0 {
		transport.mu.Lock()
		now := time.Now()
		if now.Before(transport.next) {
			time.Sleep(transport.next.Sub(now))
			now = time.Now()
		}
		transport.next = now.Add(transport.Spacing)
		transport.mu.Unlock()
	}
	return transport.Base.RoundTrip(request)
}

func runBulkCommitMode(options bulkOptions) (streamReport, error) {
	if options.PackagesDir == "" || options.CommitsDir == "" || options.CheckpointPath == "" {
		return streamReport{}, fmt.Errorf("bulk commit mode requires package cache, commit cache, and checkpoint")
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

	targets, err := loadBulkTargets(options.PackagesDir, options.CommitsDir)
	if err != nil {
		return streamReport{}, err
	}
	targetURLs := make(map[string]bool, len(targets))
	for _, target := range targets {
		targetURLs[target.URL] = true
	}
	completed, err := loadCheckpoint(options.CheckpointPath, from, to, options.IncludeMerges, options.LowMentions)
	if err != nil {
		return streamReport{}, err
	}
	canonicalizeCheckpoint(completed, targets)

	checkpointFile, err := os.OpenFile(options.CheckpointPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return streamReport{}, fmt.Errorf("open checkpoint: %w", err)
	}
	defer checkpointFile.Close()
	checkpointWriter := bufio.NewWriter(checkpointFile)
	defer checkpointWriter.Flush()

	transport := &rateLimitedTransport{
		Base:    http.DefaultTransport,
		Spacing: options.RequestSpacing,
	}
	client := &http.Client{
		Timeout:   90 * time.Second,
		Transport: transport,
	}

	pending := make([]bulkTarget, 0, len(targets))
	unavailable := make([]checkpointRecord, 0)
	for _, target := range targets {
		if previous, ok := completed[target.URL]; ok &&
			previous.SourceLastSyncedAt == target.SourceLastSyncedAt {
			continue
		}
		if target.CommitsURL == "" || target.SourceLastSyncedAt == "" {
			unavailable = append(unavailable, unavailableRecord(target, from, to, options.IncludeMerges, options.LowMentions))
			continue
		}
		pending = append(pending, target)
	}

	tasks := make(chan bulkTarget)
	results := make(chan bulkResult)
	var workers sync.WaitGroup
	for range options.Workers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for target := range tasks {
				results <- scanBulkTarget(client, target, options.UserAgent, from, to, options.IncludeMerges, options.LowMentions)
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
	failures := make([]checkpointRecord, 0)
	for result := range results {
		processed++
		if result.Err != nil {
			result.Record.Repository.Error = result.Err.Error()
			failures = append(failures, result.Record)
			fmt.Fprintf(os.Stderr, "[%d/%d] error %s: %v\n", processed, len(pending), result.Record.Repository.URL, result.Err)
			continue
		}
		if err := appendCheckpoint(checkpointWriter, result.Record); err != nil {
			return streamReport{}, err
		}
		completed[result.Record.Repository.URL] = result.Record
		fmt.Fprintf(
			os.Stderr,
			"[%d/%d] %s commits=%d marked=%d redmonk=%d\n",
			processed,
			len(pending),
			result.Record.Repository.URL,
			result.Record.Repository.Summary.Commits,
			result.Record.Repository.Summary.Marked,
			result.Record.Repository.Summary.RedMonkCompatible,
		)
	}

	records := make([]checkpointRecord, 0, len(completed)+len(unavailable)+len(failures))
	for repositoryURL, record := range completed {
		if targetURLs[repositoryURL] {
			records = append(records, record)
		}
	}
	records = append(records, unavailable...)
	records = append(records, failures...)
	return reportFromCheckpoint(records, from, to), nil
}

func loadBulkTargets(packagesDir, commitsDir string) ([]bulkTarget, error) {
	repositories, err := loadPackages(packagesDir)
	if err != nil {
		return nil, err
	}
	if _, _, err := loadCommits(commitsDir, repositories); err != nil {
		return nil, err
	}

	targets := make([]bulkTarget, 0, len(repositories))
	for _, repository := range repositories {
		ecosystems := make([]string, 0, len(repository.Ecosystems))
		for ecosystem := range repository.Ecosystems {
			ecosystems = append(ecosystems, ecosystem)
		}
		sort.Strings(ecosystems)
		lastSyncedAt := ""
		if !repository.LastSyncedAt.IsZero() {
			lastSyncedAt = repository.LastSyncedAt.UTC().Format(time.RFC3339Nano)
		}
		targets = append(targets, bulkTarget{
			URL:                repository.URL,
			CommitsURL:         repository.CommitsURL,
			SourceLastSyncedAt: lastSyncedAt,
			Aliases:            sortedKeys(repository.Aliases),
			Ecosystems:         ecosystems,
			PackageCount:       repository.PackageCount,
			DependentReposMax:  repository.DependentReposMax,
		})
	}
	sort.Slice(targets, func(i, j int) bool {
		return targets[i].URL < targets[j].URL
	})
	return targets, nil
}

func sortedKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func canonicalizeCheckpoint(records map[string]checkpointRecord, targets []bulkTarget) {
	for _, target := range targets {
		if _, ok := records[target.URL]; ok {
			continue
		}
		for _, alias := range target.Aliases {
			record, ok := records[alias]
			if !ok || record.SourceLastSyncedAt != target.SourceLastSyncedAt {
				continue
			}
			record.Repository.URL = target.URL
			record.Repository.Ecosystems = target.Ecosystems
			record.Repository.PackageCount = target.PackageCount
			record.Repository.DependentReposMax = target.DependentReposMax
			for index := range record.Findings {
				record.Findings[index].Repository = target.URL
			}
			records[target.URL] = record
			break
		}
	}
}

func scanBulkTarget(client *http.Client, target bulkTarget, userAgent string, from, to time.Time, includeMerges, lowMentions bool) bulkResult {
	item := streamRepository{
		URL:                target.URL,
		CommitsURL:         target.CommitsURL,
		SourceLastSyncedAt: target.SourceLastSyncedAt,
		SourceAvailable:    true,
		Ecosystems:         target.Ecosystems,
		PackageCount:       target.PackageCount,
		DependentReposMax:  target.DependentReposMax,
	}
	findings, summary, months, err := scanCommitPages(
		client,
		target.URL,
		target.CommitsURL,
		userAgent,
		from,
		to,
		includeMerges,
		lowMentions,
	)
	return bulkResult{
		Record: checkpointRecord{
			Version:            checkpointVersion,
			DetectorVersion:    detectorVersion,
			From:               from.Format(time.RFC3339),
			To:                 to.Format(time.RFC3339),
			SourceLastSyncedAt: target.SourceLastSyncedAt,
			IncludeMerges:      includeMerges,
			LowMentions:        lowMentions,
			Repository:         itemWithSummary(item, summary),
			Months:             months,
			Findings:           findings,
		},
		Err: err,
	}
}

func itemWithSummary(item streamRepository, summary periodAggregate) streamRepository {
	item.Summary = summary
	return item
}

func unavailableRecord(target bulkTarget, from, to time.Time, includeMerges, lowMentions bool) checkpointRecord {
	return checkpointRecord{
		Version:            checkpointVersion,
		DetectorVersion:    detectorVersion,
		From:               from.Format(time.RFC3339),
		To:                 to.Format(time.RFC3339),
		SourceLastSyncedAt: target.SourceLastSyncedAt,
		IncludeMerges:      includeMerges,
		LowMentions:        lowMentions,
		Repository: streamRepository{
			URL:                target.URL,
			CommitsURL:         target.CommitsURL,
			SourceLastSyncedAt: target.SourceLastSyncedAt,
			SourceAvailable:    false,
			Ecosystems:         target.Ecosystems,
			PackageCount:       target.PackageCount,
			DependentReposMax:  target.DependentReposMax,
			Error:              "repository has no synced commit data",
		},
		Months: map[string]periodAggregate{},
	}
}

func loadCheckpoint(path string, from, to time.Time, includeMerges, lowMentions bool) (map[string]checkpointRecord, error) {
	records := map[string]checkpointRecord{}
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return records, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open checkpoint: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		var record checkpointRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return nil, fmt.Errorf("decode checkpoint line %d: %w", line, err)
		}
		if record.Version != checkpointVersion {
			return nil, fmt.Errorf("checkpoint line %d uses version %d, want %d", line, record.Version, checkpointVersion)
		}
		if record.DetectorVersion != detectorVersion {
			return nil, fmt.Errorf("checkpoint detector version does not match current detector")
		}
		if record.From != from.Format(time.RFC3339) || record.To != to.Format(time.RFC3339) {
			return nil, fmt.Errorf("checkpoint date range does not match requested range")
		}
		if record.IncludeMerges != includeMerges {
			return nil, fmt.Errorf("checkpoint merge setting does not match requested setting")
		}
		if record.LowMentions != lowMentions {
			return nil, fmt.Errorf("checkpoint low-mention setting does not match requested setting")
		}
		records[record.Repository.URL] = record
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read checkpoint: %w", err)
	}
	return records, nil
}

func appendCheckpoint(writer *bufio.Writer, record checkpointRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode checkpoint: %w", err)
	}
	if _, err := writer.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write checkpoint: %w", err)
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("flush checkpoint: %w", err)
	}
	return nil
}

func reportFromCheckpoint(records []checkpointRecord, from, to time.Time) streamReport {
	result := streamReport{
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
		DetectorVersion: detectorVersion,
		From:            from.Format(time.RFC3339),
		To:              to.Format(time.RFC3339),
		Repositories:    make([]streamRepository, 0, len(records)),
		ByMonth:         map[string]periodAggregate{},
		ByEcosystem:     map[string]periodAggregate{},
		Findings:        []markedCommit{},
	}
	for _, record := range records {
		refreshCheckpointValidation(&record)
		result.Repositories = append(result.Repositories, record.Repository)
		result.Findings = append(result.Findings, record.Findings...)
		if record.Repository.SourceAvailable && record.Repository.Error == "" {
			result.RepositoriesScanned++
			mergeAggregate(&result.Overall, record.Repository.Summary)
			for month, summary := range record.Months {
				current := result.ByMonth[month]
				mergeAggregate(&current, summary)
				result.ByMonth[month] = current
			}
			for _, ecosystem := range record.Repository.Ecosystems {
				current := result.ByEcosystem[ecosystem]
				mergeAggregate(&current, record.Repository.Summary)
				result.ByEcosystem[ecosystem] = current
			}
		} else if !record.Repository.SourceAvailable {
			result.RepositoriesUnavailable++
		} else {
			result.RepositoriesFailed++
		}
	}
	sort.Slice(result.Repositories, func(i, j int) bool {
		return result.Repositories[i].URL < result.Repositories[j].URL
	})
	sort.Slice(result.Findings, func(i, j int) bool {
		if result.Findings[i].Timestamp != result.Findings[j].Timestamp {
			return result.Findings[i].Timestamp < result.Findings[j].Timestamp
		}
		if result.Findings[i].Repository != result.Findings[j].Repository {
			return result.Findings[i].Repository < result.Findings[j].Repository
		}
		return result.Findings[i].SHA < result.Findings[j].SHA
	})
	finalizePeriod(&result.Overall)
	for month, summary := range result.ByMonth {
		finalizePeriod(&summary)
		result.ByMonth[month] = summary
	}
	for ecosystem, summary := range result.ByEcosystem {
		finalizePeriod(&summary)
		result.ByEcosystem[ecosystem] = summary
	}
	return result
}

func refreshCheckpointValidation(record *checkpointRecord) {
	resetValidatedAggregate(&record.Repository.Summary)
	for month, summary := range record.Months {
		resetValidatedAggregate(&summary)
		record.Months[month] = summary
	}
	for _, commit := range record.Findings {
		addValidatedCommit(&record.Repository.Summary, commit)
		timestamp, err := time.Parse(time.RFC3339Nano, commit.Timestamp)
		if err != nil {
			continue
		}
		month := timestamp.UTC().Format("2006-01")
		summary, ok := record.Months[month]
		if !ok {
			continue
		}
		addValidatedCommit(&summary, commit)
		record.Months[month] = summary
	}
	finalizePeriod(&record.Repository.Summary)
	for month, summary := range record.Months {
		finalizePeriod(&summary)
		record.Months[month] = summary
	}
}

func resetValidatedAggregate(summary *periodAggregate) {
	summary.Validated = 0
	summary.ValidatedAssistedTrailer = 0
	summary.ValidatedShare = 0
	summary.ValidatedToolCounts = map[string]int64{}
}

func addValidatedCommit(summary *periodAggregate, commit markedCommit) {
	validated := false
	validatedAssistedTrailer := false
	tools := map[string]bool{}
	for _, finding := range commit.Findings {
		if !validatedAIFinding(finding) {
			continue
		}
		validated = true
		tools[finding.Tool] = true
		if finding.Signal == "assisted_trailer" {
			validatedAssistedTrailer = true
		}
	}
	if validated {
		summary.Validated++
	}
	if validatedAssistedTrailer {
		summary.ValidatedAssistedTrailer++
	}
	for tool := range tools {
		summary.ValidatedToolCounts[tool]++
	}
}
