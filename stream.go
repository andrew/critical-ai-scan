package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/chaoss/disclosure/detection"
	"github.com/chaoss/disclosure/detection/committer"
	"github.com/chaoss/disclosure/detection/toolmention"
	"github.com/chaoss/disclosure/detection/trailer"
)

type apiCommit struct {
	SHA       string `json:"sha"`
	Message   string `json:"message"`
	Author    string `json:"author"`
	Committer string `json:"committer"`
	Timestamp string `json:"timestamp"`
	Merge     bool   `json:"merge"`
}

type commitFinding struct {
	Tool       string `json:"tool"`
	Model      string `json:"model,omitempty"`
	Detector   string `json:"detector"`
	Signal     string `json:"signal"`
	Confidence string `json:"confidence"`
	Field      string `json:"field"`
}

type markedCommit struct {
	Repository string          `json:"repository"`
	SHA        string          `json:"sha"`
	Timestamp  string          `json:"timestamp"`
	Autonomous bool            `json:"autonomous"`
	Assisted   bool            `json:"assisted"`
	Findings   []commitFinding `json:"findings"`
}

type periodAggregate struct {
	Commits                  int64            `json:"commits"`
	Marked                   int64            `json:"marked"`
	Autonomous               int64            `json:"autonomous"`
	Coauthored               int64            `json:"coauthored"`
	AssistedTrailer          int64            `json:"assisted_trailer"`
	ToolAttribution          int64            `json:"tool_attribution"`
	RedMonkCompatible        int64            `json:"redmonk_compatible"`
	RedMonkShare             float64          `json:"redmonk_share"`
	Validated                int64            `json:"validated"`
	ValidatedAssistedTrailer int64            `json:"validated_assisted_trailer"`
	ValidatedShare           float64          `json:"validated_share"`
	Assisted                 int64            `json:"assisted"`
	Overlap                  int64            `json:"overlap"`
	LowOnly                  int64            `json:"low_only"`
	Share                    float64          `json:"share"`
	ToolCounts               map[string]int64 `json:"tool_counts"`
	RedMonkToolCounts        map[string]int64 `json:"redmonk_tool_counts"`
	ValidatedToolCounts      map[string]int64 `json:"validated_tool_counts"`
}

type streamRepository struct {
	URL                string          `json:"url"`
	Source             string          `json:"source,omitempty"`
	CommitsURL         string          `json:"commits_url,omitempty"`
	SourceLastSyncedAt string          `json:"source_last_synced_at,omitempty"`
	SourceHead         string          `json:"source_head,omitempty"`
	SourceAvailable    bool            `json:"source_available"`
	Ecosystems         []string        `json:"ecosystems,omitempty"`
	PackageCount       int64           `json:"package_count,omitempty"`
	DependentReposMax  int64           `json:"dependent_repos_max,omitempty"`
	PastYearCommitHint int64           `json:"past_year_commit_hint,omitempty"`
	CloneBytes         int64           `json:"clone_bytes,omitempty"`
	CloneDurationMS    int64           `json:"clone_duration_ms,omitempty"`
	CloneFallback      string          `json:"clone_fallback,omitempty"`
	FilterApplied      bool            `json:"filter_applied"`
	Shallow            bool            `json:"shallow"`
	OldestCommitterAt  string          `json:"oldest_committer_at,omitempty"`
	NewestCommitterAt  string          `json:"newest_committer_at,omitempty"`
	Summary            periodAggregate `json:"summary"`
	Error              string          `json:"error,omitempty"`
}

type streamReport struct {
	GeneratedAt             string                     `json:"generated_at"`
	DetectorVersion         string                     `json:"detector_version"`
	From                    string                     `json:"from"`
	To                      string                     `json:"to"`
	RepositoriesScanned     int64                      `json:"repositories_scanned"`
	RepositoriesUnavailable int64                      `json:"repositories_unavailable"`
	RepositoriesFailed      int64                      `json:"repositories_failed"`
	Repositories            []streamRepository         `json:"repositories,omitempty"`
	Overall                 periodAggregate            `json:"overall"`
	ByMonth                 map[string]periodAggregate `json:"by_month"`
	ByEcosystem             map[string]periodAggregate `json:"by_ecosystem,omitempty"`
	Findings                []markedCommit             `json:"findings,omitempty"`
}

type scannedCommit struct {
	Autonomous      bool
	Coauthored      bool
	AssistedTrailer bool
	ToolAttribution bool
	Assisted        bool
	LowOnly         bool
	Findings        []commitFinding
}

func runCommitMode(repositoriesFile, fromRaw, toRaw, userAgent string, includeMerges, lowMentions bool) (streamReport, error) {
	if repositoriesFile == "" || fromRaw == "" || toRaw == "" {
		return streamReport{}, fmt.Errorf("commit mode requires -repositories, -from, and -to")
	}
	from, err := time.Parse(time.RFC3339, fromRaw)
	if err != nil {
		return streamReport{}, fmt.Errorf("parse from: %w", err)
	}
	to, err := time.Parse(time.RFC3339, toRaw)
	if err != nil {
		return streamReport{}, fmt.Errorf("parse to: %w", err)
	}
	repositories, err := readRepositoryList(repositoriesFile)
	if err != nil {
		return streamReport{}, err
	}

	client := &http.Client{Timeout: 90 * time.Second}
	result := streamReport{
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
		DetectorVersion: detectorVersion,
		From:            from.Format(time.RFC3339),
		To:              to.Format(time.RFC3339),
		Repositories:    []streamRepository{},
		ByMonth:         map[string]periodAggregate{},
		ByEcosystem:     map[string]periodAggregate{},
		Findings:        []markedCommit{},
	}

	for _, repositoryURL := range repositories {
		item := streamRepository{URL: repositoryURL}
		source, err := lookupCommitRecord(client, repositoryURL, userAgent)
		if err != nil {
			item.Error = err.Error()
			result.Repositories = append(result.Repositories, item)
			result.RepositoriesFailed++
			continue
		}
		item.CommitsURL = strings.Replace(source.CommitsURL, "http://commits.ecosyste.ms", "https://commits.ecosyste.ms", 1)
		item.SourceLastSyncedAt = source.LastSyncedAt
		if item.CommitsURL == "" || item.SourceLastSyncedAt == "" {
			item.Error = "repository has no synced commit data"
			result.Repositories = append(result.Repositories, item)
			result.RepositoriesUnavailable++
			continue
		}
		item.SourceAvailable = true
		findings, summary, months, err := scanCommitPages(client, repositoryURL, item.CommitsURL, userAgent, from, to, includeMerges, lowMentions)
		if err != nil {
			item.Error = err.Error()
		}
		item.Summary = summary
		result.Repositories = append(result.Repositories, item)
		if item.Error == "" {
			result.RepositoriesScanned++
		} else {
			result.RepositoriesFailed++
		}
		result.Findings = append(result.Findings, findings...)
		mergeAggregate(&result.Overall, summary)
		for month, monthSummary := range months {
			current := result.ByMonth[month]
			mergeAggregate(&current, monthSummary)
			result.ByMonth[month] = current
		}
	}

	finalizePeriod(&result.Overall)
	for month, summary := range result.ByMonth {
		finalizePeriod(&summary)
		result.ByMonth[month] = summary
	}
	sort.Slice(result.Findings, func(i, j int) bool {
		if result.Findings[i].Timestamp != result.Findings[j].Timestamp {
			return result.Findings[i].Timestamp < result.Findings[j].Timestamp
		}
		if result.Findings[i].Repository != result.Findings[j].Repository {
			return result.Findings[i].Repository < result.Findings[j].Repository
		}
		return result.Findings[i].SHA < result.Findings[j].SHA
	})
	return result, nil
}

func readRepositoryList(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open repository list: %w", err)
	}
	defer file.Close()

	var repositories []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		repositoryURL := normalizeRepositoryURL(scanner.Text())
		if repositoryURL != "" {
			repositories = append(repositories, repositoryURL)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read repository list: %w", err)
	}
	return repositories, nil
}

func lookupCommitRecord(client *http.Client, repositoryURL, userAgent string) (commitRecord, error) {
	endpoint := "https://commits.ecosyste.ms/api/v1/repositories/lookup?url=" +
		url.QueryEscape(repositoryURL)
	body, err := getJSON(client, endpoint, userAgent)
	if err != nil {
		return commitRecord{}, fmt.Errorf("lookup %s: %w", repositoryURL, err)
	}
	var record commitRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return commitRecord{}, fmt.Errorf("decode lookup %s: %w", repositoryURL, err)
	}
	if record.CommitsURL == "" {
		return commitRecord{}, fmt.Errorf("lookup %s returned no commits URL", repositoryURL)
	}
	return record, nil
}

func scanCommitPages(client *http.Client, repositoryURL, commitsURL, userAgent string, from, to time.Time, includeMerges, lowMentions bool) ([]markedCommit, periodAggregate, map[string]periodAggregate, error) {
	var findings []markedCommit
	summary := periodAggregate{}
	months := map[string]periodAggregate{}

	for page := 1; page <= 1000; page++ {
		endpoint, err := pageURL(commitsURL, page)
		if err != nil {
			return findings, summary, months, err
		}
		body, err := getJSON(client, endpoint, userAgent)
		if err != nil {
			return findings, summary, months, err
		}
		var commits []apiCommit
		if err := json.Unmarshal(body, &commits); err != nil {
			return findings, summary, months, fmt.Errorf("decode %s: %w", endpoint, err)
		}
		if len(commits) == 0 {
			break
		}

		reachedStart := false
		for _, commit := range commits {
			timestamp, err := time.Parse(time.RFC3339Nano, commit.Timestamp)
			if err != nil {
				continue
			}
			if timestamp.Before(from) {
				reachedStart = true
				continue
			}
			if timestamp.After(to) || (commit.Merge && !includeMerges) {
				continue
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
		if reachedStart || len(commits) < 1000 {
			break
		}
	}

	finalizePeriod(&summary)
	for month, monthSummary := range months {
		finalizePeriod(&monthSummary)
		months[month] = monthSummary
	}
	return findings, summary, months, nil
}

func pageURL(raw string, page int) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	query.Set("per_page", "1000")
	query.Set("page", fmt.Sprintf("%d", page))
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func getJSON(client *http.Client, endpoint, userAgent string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		request, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("User-Agent", userAgent)
		response, err := client.Do(request)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		body, readErr := io.ReadAll(response.Body)
		closeErr := response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			return body, nil
		}
		lastErr = fmt.Errorf("%s returned %s", endpoint, response.Status)
		if response.StatusCode < 500 && response.StatusCode != http.StatusTooManyRequests {
			break
		}
		time.Sleep(time.Duration(attempt+1) * time.Second)
	}
	return nil, lastErr
}

func scanOneAPICommit(commit apiCommit) scannedCommit {
	return scanOneAPICommitWithOptions(commit, true)
}

func scanOneAPICommitWithOptions(commit apiCommit, lowMentions bool) scannedCommit {
	identityDetector := &committer.Detector{}
	trailerDetector := &trailer.Detector{}

	var findings []commitFinding
	seen := map[string]bool{}
	autonomous := false
	coauthored := false
	assistedTrailer := false
	toolAttribution := false
	assisted := false

	for _, identity := range []struct {
		field string
		value string
	}{
		{field: "author", value: commit.Author},
		{field: "committer", value: commit.Committer},
	} {
		email := emailFromIdentity(identity.value)
		for _, finding := range identityDetector.Detect(detection.Input{CommitEmail: email}) {
			autonomous = true
			findings = appendUniqueFinding(findings, seen, finding, identity.field)
		}
	}

	input := detection.Input{CommitMessage: commit.Message}
	if shouldScanTrailers(commit.Message) {
		for _, finding := range trailerDetector.Detect(input) {
			if finding.Confidence >= detection.ConfidenceMedium {
				assisted = true
				switch signalKind(finding) {
				case "coauthored":
					coauthored = true
				case "assisted_trailer":
					assistedTrailer = true
				case "tool_attribution":
					toolAttribution = true
				}
				findings = appendUniqueFinding(findings, seen, finding, "message")
			}
		}
	}

	lowMention := false
	if lowMentions {
		mentionDetector := &toolmention.Detector{}
		for _, finding := range mentionDetector.Detect(input) {
			lowMention = true
			if !autonomous && !assisted {
				findings = appendUniqueFinding(findings, seen, finding, "message")
			}
		}
	}

	return scannedCommit{
		Autonomous:      autonomous,
		Coauthored:      coauthored,
		AssistedTrailer: assistedTrailer,
		ToolAttribution: toolAttribution,
		Assisted:        assisted,
		LowOnly:         lowMention && !autonomous && !assisted,
		Findings:        findings,
	}
}

func shouldScanTrailers(message string) bool {
	lower := strings.ToLower(message)
	if strings.HasPrefix(lower, detection.AiderCommitPrefix) ||
		strings.Contains(lower, "co-authored-by:") ||
		strings.Contains(lower, "assisted-by:") {
		return true
	}
	if strings.Contains(message, detection.ClaudeAttributionText) ||
		strings.Contains(message, "Replit-Commit-Author:") {
		return true
	}
	for _, trailerName := range detection.EntireIOTrailers {
		if strings.Contains(message, "\n"+trailerName+":") {
			return true
		}
	}
	return false
}

func emailFromIdentity(identity string) string {
	start := strings.LastIndex(identity, "<")
	end := strings.LastIndex(identity, ">")
	if start >= 0 && end > start {
		return strings.ToLower(strings.TrimSpace(identity[start+1 : end]))
	}
	return strings.ToLower(strings.TrimSpace(identity))
}

func appendUniqueFinding(items []commitFinding, seen map[string]bool, finding detection.Finding, field string) []commitFinding {
	signal := signalKind(finding)
	key := fmt.Sprintf("%s|%s|%s|%s|%s|%s", finding.Detector, finding.Tool, finding.Model, signal, finding.Confidence.String(), field)
	if seen[key] {
		return items
	}
	seen[key] = true
	return append(items, commitFinding{
		Tool:       finding.Tool,
		Model:      finding.Model,
		Detector:   finding.Detector,
		Signal:     signal,
		Confidence: finding.Confidence.String(),
		Field:      field,
	})
}

func signalKind(finding detection.Finding) string {
	switch {
	case finding.Detector == "committer":
		return "agent_identity"
	case finding.Detector == "toolmention":
		return "tool_mention"
	case strings.HasPrefix(finding.Detail, "Co-Authored-By trailer"):
		return "coauthored"
	case strings.HasPrefix(finding.Detail, "Assisted-By trailer"):
		return "assisted_trailer"
	case strings.HasPrefix(finding.Detail, "commit message matches"):
		return "tool_attribution"
	default:
		return finding.Detector
	}
}

func addScannedCommit(summary *periodAggregate, commit scannedCommit) {
	summary.Commits++
	if commit.Autonomous || commit.Assisted {
		summary.Marked++
	}
	if commit.Autonomous {
		summary.Autonomous++
	}
	if commit.Coauthored {
		summary.Coauthored++
	}
	if commit.AssistedTrailer {
		summary.AssistedTrailer++
	}
	if commit.ToolAttribution {
		summary.ToolAttribution++
	}
	if commit.Autonomous || commit.Coauthored {
		summary.RedMonkCompatible++
	}
	if commit.Assisted {
		summary.Assisted++
	}
	if commit.Autonomous && commit.Assisted {
		summary.Overlap++
	}
	if commit.LowOnly {
		summary.LowOnly++
	}
	if summary.ToolCounts == nil {
		summary.ToolCounts = map[string]int64{}
	}
	if summary.RedMonkToolCounts == nil {
		summary.RedMonkToolCounts = map[string]int64{}
	}
	if summary.ValidatedToolCounts == nil {
		summary.ValidatedToolCounts = map[string]int64{}
	}
	tools := map[string]bool{}
	redMonkTools := map[string]bool{}
	validatedTools := map[string]bool{}
	validated := false
	validatedAssistedTrailer := false
	for _, finding := range commit.Findings {
		if finding.Confidence == detection.ConfidenceLow.String() {
			continue
		}
		tools[finding.Tool] = true
		if finding.Signal == "agent_identity" || finding.Signal == "coauthored" {
			redMonkTools[finding.Tool] = true
		}
		if validatedAIFinding(finding) {
			validated = true
			validatedTools[finding.Tool] = true
			if finding.Signal == "assisted_trailer" {
				validatedAssistedTrailer = true
			}
		}
	}
	for tool := range tools {
		summary.ToolCounts[tool]++
	}
	for tool := range redMonkTools {
		summary.RedMonkToolCounts[tool]++
	}
	if validated {
		summary.Validated++
	}
	if validatedAssistedTrailer {
		summary.ValidatedAssistedTrailer++
	}
	for tool := range validatedTools {
		summary.ValidatedToolCounts[tool]++
	}
}

func mergeAggregate(target *periodAggregate, source periodAggregate) {
	target.Commits += source.Commits
	target.Marked += source.Marked
	target.Autonomous += source.Autonomous
	target.Coauthored += source.Coauthored
	target.AssistedTrailer += source.AssistedTrailer
	target.ToolAttribution += source.ToolAttribution
	target.RedMonkCompatible += source.RedMonkCompatible
	target.Validated += source.Validated
	target.ValidatedAssistedTrailer += source.ValidatedAssistedTrailer
	target.Assisted += source.Assisted
	target.Overlap += source.Overlap
	target.LowOnly += source.LowOnly
	if target.ToolCounts == nil {
		target.ToolCounts = map[string]int64{}
	}
	if target.RedMonkToolCounts == nil {
		target.RedMonkToolCounts = map[string]int64{}
	}
	if target.ValidatedToolCounts == nil {
		target.ValidatedToolCounts = map[string]int64{}
	}
	for tool, count := range source.ToolCounts {
		target.ToolCounts[tool] += count
	}
	for tool, count := range source.RedMonkToolCounts {
		target.RedMonkToolCounts[tool] += count
	}
	for tool, count := range source.ValidatedToolCounts {
		target.ValidatedToolCounts[tool] += count
	}
}

func finalizePeriod(summary *periodAggregate) {
	summary.Share = ratio(summary.Marked, summary.Commits)
	summary.RedMonkShare = ratio(summary.RedMonkCompatible, summary.Commits)
	summary.ValidatedShare = ratio(summary.Validated, summary.Commits)
	if summary.ToolCounts == nil {
		summary.ToolCounts = map[string]int64{}
	}
	if summary.RedMonkToolCounts == nil {
		summary.RedMonkToolCounts = map[string]int64{}
	}
	if summary.ValidatedToolCounts == nil {
		summary.ValidatedToolCounts = map[string]int64{}
	}
}

func validatedAIFinding(finding commitFinding) bool {
	switch finding.Signal {
	case "agent_identity", "coauthored", "tool_attribution":
		return true
	case "assisted_trailer":
		return explicitAITool(finding.Tool)
	default:
		return false
	}
}

func explicitAITool(tool string) bool {
	normalized := strings.ToLower(tool)
	for _, fragment := range []string{
		"aider",
		"amazon q",
		"anthropic",
		"antigravity",
		"antitygravity",
		"chatgpt",
		"claude",
		"codex",
		"copilot",
		"cursor",
		"deepseek",
		"devin",
		"devx/",
		"entireio",
		"fable",
		"gemini",
		"gemma",
		"glm",
		"gpt",
		"grok",
		"ibm bob",
		"kimi",
		"kres",
		"mimo",
		"openai",
		"opencode",
		"open code",
		"opus",
		"qwen",
		"replit",
		"sline",
		"sonnet",
		"trae",
		"z-ai",
		"zcode",
	} {
		if strings.Contains(normalized, fragment) {
			return true
		}
	}
	return containsASCIIWord(normalized, "ai")
}

func containsASCIIWord(value, word string) bool {
	for offset := 0; offset <= len(value)-len(word); {
		index := strings.Index(value[offset:], word)
		if index < 0 {
			return false
		}
		index += offset
		beforeWord := index == 0 || !isASCIIWordByte(value[index-1])
		after := index + len(word)
		afterWord := after == len(value) || !isASCIIWordByte(value[after])
		if beforeWord && afterWord {
			return true
		}
		offset = index + 1
	}
	return false
}

func isASCIIWordByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || value == '_'
}
