package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/chaoss/disclosure/detection"
	"github.com/chaoss/disclosure/detection/committer"
)

type packageCache struct {
	Packages []packageRecord `json:"packages"`
}

type packageRepoMetadata struct {
	HTMLURL       string   `json:"html_url"`
	PreviousNames []string `json:"previous_names"`
}

type packageRecord struct {
	PURL                string              `json:"purl"`
	Ecosystem           string              `json:"ecosystem"`
	RepositoryURL       string              `json:"repository_url"`
	DependentReposCount int64               `json:"dependent_repos_count"`
	RepoMetadata        packageRepoMetadata `json:"repo_metadata"`
}

type hostRecord struct {
	URL string `json:"url"`
}

type authorRecord struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Login string `json:"login"`
	Count int64  `json:"count"`
}

type commitRecord struct {
	FullName             string         `json:"full_name"`
	PastYearTotalCommits int64          `json:"past_year_total_commits"`
	PastYearCommitters   []authorRecord `json:"past_year_committers"`
	LastSyncedAt         string         `json:"last_synced_at"`
	CommitsURL           string         `json:"commits_url"`
	Host                 hostRecord     `json:"host"`
}

type repository struct {
	URL               string
	Aliases           map[string]bool
	Ecosystems        map[string]bool
	PackageCount      int64
	DependentReposMax int64
	CommitData        bool
	PastYearCommits   int64
	AICommits         int64
	ToolCounts        map[string]int64
	LastSyncedAt      time.Time
	CommitsURL        string
}

type aggregate struct {
	Repositories         int64            `json:"repositories"`
	RepositoriesWithData int64            `json:"repositories_with_data"`
	RepositoriesWithAI   int64            `json:"repositories_with_ai"`
	PastYearCommits      int64            `json:"past_year_commits"`
	AICommits            int64            `json:"ai_commits"`
	AIShare              float64          `json:"ai_share"`
	ToolCounts           map[string]int64 `json:"tool_counts"`
}

type repositoryResult struct {
	URL               string           `json:"url"`
	Ecosystems        []string         `json:"ecosystems"`
	PackageCount      int64            `json:"package_count"`
	DependentReposMax int64            `json:"dependent_repos_max"`
	PastYearCommits   int64            `json:"past_year_commits"`
	AICommits         int64            `json:"ai_commits"`
	AIShare           float64          `json:"ai_share"`
	ToolCounts        map[string]int64 `json:"tool_counts"`
	LastSyncedAt      string           `json:"last_synced_at"`
}

type report struct {
	GeneratedAt      string               `json:"generated_at"`
	Signal           string               `json:"signal"`
	Overall          aggregate            `json:"overall"`
	ByEcosystem      map[string]aggregate `json:"by_ecosystem"`
	TopRepositories  []repositoryResult   `json:"top_repositories"`
	CommitCacheFiles int64                `json:"commit_cache_files"`
	NullCacheFiles   int64                `json:"null_cache_files"`
}

func main() {
	mode := flag.String("mode", "aggregate", "aggregate cached author counts, scan commit API data, scan git history, or inventory repository instruction files")
	packagesDir := flag.String("packages-cache", "", "path to weekend-at-bernies package cache")
	commitsDir := flag.String("commits-cache", "", "path to weekend-at-bernies commit cache")
	repositoriesFile := flag.String("repositories", "", "newline-delimited repository URLs for commit or git mode")
	from := flag.String("from", "", "inclusive RFC3339 timestamp for commit or git mode")
	to := flag.String("to", "", "inclusive RFC3339 timestamp for commit or git mode")
	userAgent := flag.String("user-agent", "critical-ai-research (andrew@ecosyste.ms)", "HTTP User-Agent, including contact address")
	checkpoint := flag.String("checkpoint", "", "JSONL checkpoint for bulk commit or git mode")
	workers := flag.Int("workers", 4, "number of repository workers for bulk commit mode")
	requestSpacing := flag.Duration("request-spacing", 750*time.Millisecond, "minimum spacing between API requests in bulk commit mode")
	summaryOnly := flag.Bool("summary-only", false, "omit repositories and findings from commit-mode output")
	includeMerges := flag.Bool("include-merges", false, "include merge commits in commit-mode counts")
	lowMentions := flag.Bool("low-mentions", false, "scan low-confidence tool-name mentions in commit messages")
	top := flag.Int("top", 25, "number of repositories to include")
	gitWorkers := flag.Int("git-workers", 2, "number of temporary git clones processed concurrently")
	gitLimit := flag.Int("git-limit", 0, "maximum git candidates to scan, zero for all")
	gitCandidates := flag.String("git-candidates", "active", "git candidate set: active or all")
	gitTempRoot := flag.String("git-temp-root", os.TempDir(), "parent directory for temporary git clones")
	gitCloneFilter := flag.String("git-clone-filter", "tree:0", "partial clone object filter")
	gitCloneTimeout := flag.Duration("git-clone-timeout", 10*time.Minute, "timeout for each clone and history scan")
	gitHubOnly := flag.Bool("github-only", false, "limit git mode to GitHub repositories")
	gitReportOnly := flag.Bool("git-report-only", false, "report completed git or instruction checkpoints without cloning pending repositories")
	gitExclude := flag.String("git-exclude", "", "newline-delimited repository URLs to omit from git scans and reports")
	outputPath := flag.String("output", "", "write the JSON report to a file instead of standard output")
	flag.Parse()

	if *mode == "instructions" {
		err := runInstructionCommand(instructionOptions{
			PackagesDir:      *packagesDir,
			CommitsDir:       *commitsDir,
			RepositoriesFile: *repositoriesFile,
			ExcludeFile:      *gitExclude,
			CheckpointPath:   *checkpoint,
			UserAgent:        *userAgent,
			Workers:          *gitWorkers,
			Limit:            *gitLimit,
			Candidates:       *gitCandidates,
			TempRoot:         *gitTempRoot,
			CloneTimeout:     *gitCloneTimeout,
			GitHubOnly:       *gitHubOnly,
			ReportOnly:       *gitReportOnly,
		}, *summaryOnly, *outputPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	if *mode == "git" {
		result, err := runGitMode(gitOptions{
			PackagesDir:      *packagesDir,
			CommitsDir:       *commitsDir,
			RepositoriesFile: *repositoriesFile,
			ExcludeFile:      *gitExclude,
			CheckpointPath:   *checkpoint,
			FromRaw:          *from,
			ToRaw:            *to,
			UserAgent:        *userAgent,
			Workers:          *gitWorkers,
			Limit:            *gitLimit,
			Candidates:       *gitCandidates,
			TempRoot:         *gitTempRoot,
			CloneFilter:      *gitCloneFilter,
			CloneTimeout:     *gitCloneTimeout,
			IncludeMerges:    *includeMerges,
			LowMentions:      *lowMentions,
			GitHubOnly:       *gitHubOnly,
			ReportOnly:       *gitReportOnly,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if *summaryOnly {
			result.Repositories = nil
			result.Findings = nil
		}
		if err := writeJSONReport(*outputPath, result); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	if *mode == "commits" {
		var result streamReport
		var err error
		if *packagesDir != "" || *commitsDir != "" || *checkpoint != "" {
			result, err = runBulkCommitMode(bulkOptions{
				PackagesDir:    *packagesDir,
				CommitsDir:     *commitsDir,
				CheckpointPath: *checkpoint,
				FromRaw:        *from,
				ToRaw:          *to,
				UserAgent:      *userAgent,
				Workers:        *workers,
				RequestSpacing: *requestSpacing,
				IncludeMerges:  *includeMerges,
				LowMentions:    *lowMentions,
			})
		} else {
			result, err = runCommitMode(*repositoriesFile, *from, *to, *userAgent, *includeMerges, *lowMentions)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if *summaryOnly {
			result.Repositories = nil
			result.Findings = nil
		}
		if err := writeJSONReport(*outputPath, result); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	if *mode != "aggregate" {
		fmt.Fprintf(os.Stderr, "unknown mode %q\n", *mode)
		os.Exit(2)
	}

	if *packagesDir == "" || *commitsDir == "" {
		flag.Usage()
		os.Exit(2)
	}

	repositories, err := loadPackages(*packagesDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	cacheFiles, nullFiles, err := loadCommits(*commitsDir, repositories)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	result := buildReport(repositories, *top)
	result.CommitCacheFiles = cacheFiles
	result.NullCacheFiles = nullFiles

	if err := writeJSONReport(*outputPath, result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func writeJSONReport(path string, value any) (returnErr error) {
	writer := os.Stdout
	if path != "" {
		file, err := os.Create(path)
		if err != nil {
			return fmt.Errorf("create JSON report: %w", err)
		}
		writer = file
		defer func() {
			if err := file.Close(); returnErr == nil && err != nil {
				returnErr = fmt.Errorf("close JSON report: %w", err)
			}
		}()
	}

	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return fmt.Errorf("encode JSON report: %w", err)
	}
	return nil
}

func loadPackages(dir string) (map[string]*repository, error) {
	var packages []packageRecord
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		var cached packageCache
		if err := json.Unmarshal(data, &cached); err != nil {
			return fmt.Errorf("decode %s: %w", path, err)
		}

		packages = append(packages, cached.Packages...)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load package cache: %w", err)
	}

	aliases := buildRepositoryAliases(packages)
	repositories := map[string]*repository{}
	for _, pkg := range packages {
		repoURL := normalizeRepositoryURL(pkg.RepositoryURL)
		if canonical := aliases[repoURL]; canonical != "" {
			repoURL = canonical
		}
		if repoURL == "" {
			continue
		}

		repo := repositories[repoURL]
		if repo == nil {
			repo = &repository{
				URL:        repoURL,
				Aliases:    map[string]bool{},
				Ecosystems: map[string]bool{},
				ToolCounts: map[string]int64{},
			}
			repositories[repoURL] = repo
		}
		repo.Ecosystems[pkg.Ecosystem] = true
		repo.PackageCount++
		repo.DependentReposMax = max(repo.DependentReposMax, pkg.DependentReposCount)
	}
	for alias, canonical := range aliases {
		if repo := repositories[canonical]; repo != nil && alias != canonical {
			repo.Aliases[alias] = true
		}
	}
	return repositories, nil
}

func buildRepositoryAliases(packages []packageRecord) map[string]string {
	aliases := map[string]string{}
	for _, pkg := range packages {
		canonical := normalizeRepositoryURL(pkg.RepoMetadata.HTMLURL)
		if canonical == "" {
			continue
		}
		listed := normalizeRepositoryURL(pkg.RepositoryURL)
		if listed == canonical {
			aliases[listed] = canonical
		}

		parsed, err := url.Parse(canonical)
		if err != nil || parsed.Host == "" {
			continue
		}
		for _, previousName := range pkg.RepoMetadata.PreviousNames {
			previous := normalizeRepositoryURL("https://" + parsed.Host + "/" + previousName)
			if previous != "" {
				aliases[previous] = canonical
				if listed == previous {
					aliases[listed] = canonical
				}
			}
		}
	}
	return aliases
}

func loadCommits(dir string, repositories map[string]*repository) (int64, int64, error) {
	var cacheFiles int64
	var nullFiles int64
	detector := &committer.Detector{}
	repositoryAliases := map[string]*repository{}
	for _, repo := range repositories {
		for alias := range repo.Aliases {
			repositoryAliases[alias] = repo
		}
	}

	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		cacheFiles++

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(data)) == "null" {
			nullFiles++
			return nil
		}

		var record commitRecord
		if err := json.Unmarshal(data, &record); err != nil {
			return fmt.Errorf("decode %s: %w", path, err)
		}

		repoURL := normalizeRepositoryURL(strings.TrimSuffix(record.Host.URL, "/") + "/" + record.FullName)
		repo := repositories[repoURL]
		if repo == nil {
			repo = repositoryAliases[repoURL]
			if repo == nil {
				return nil
			}
		}

		lastSyncedAt, _ := time.Parse(time.RFC3339Nano, record.LastSyncedAt)
		if repo.CommitData && (lastSyncedAt.IsZero() || !lastSyncedAt.After(repo.LastSyncedAt)) {
			return nil
		}
		repo.CommitsURL = strings.Replace(record.CommitsURL, "http://commits.ecosyste.ms", "https://commits.ecosyste.ms", 1)
		if lastSyncedAt.IsZero() {
			return nil
		}

		repo.CommitData = true
		repo.PastYearCommits = record.PastYearTotalCommits
		repo.LastSyncedAt = lastSyncedAt
		repo.AICommits = 0
		repo.ToolCounts = map[string]int64{}

		for _, author := range record.PastYearCommitters {
			email := normalizeDetectorEmail(author.Email, record.Host.URL)
			findings := detector.Detect(detection.Input{CommitEmail: email})
			for _, finding := range findings {
				repo.AICommits += author.Count
				repo.ToolCounts[finding.Tool] += author.Count
			}
		}

		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("load commit cache: %w", err)
	}
	return cacheFiles, nullFiles, nil
}

func normalizeRepositoryURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.TrimSuffix(raw, "/")
	raw = strings.TrimSuffix(raw, ".git")
	raw = strings.Replace(raw, "http://", "https://", 1)

	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return ""
	}
	host := strings.TrimPrefix(strings.ToLower(parsed.Host), "www.")
	path := strings.TrimSuffix(strings.ToLower(parsed.EscapedPath()), "/")
	if path == "" {
		return ""
	}
	unescaped, err := url.PathUnescape(path)
	if err == nil {
		path = unescaped
	}
	if host == "github.com" {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) < 2 {
			return ""
		}
		path = "/" + strings.Join(parts[:2], "/")
	}
	result := "https://" + host + path
	if host != "github.com" && parsed.RawQuery != "" {
		result += "?" + strings.ToLower(parsed.RawQuery)
	}
	if host != "github.com" && parsed.Fragment != "" {
		result += "#" + strings.ToLower(parsed.Fragment)
	}
	return result
}

func normalizeDetectorEmail(email, hostURL string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if strings.EqualFold(strings.TrimSuffix(hostURL, "/"), "https://github.com") &&
		!strings.Contains(email, "@") &&
		strings.Contains(email, "+") {
		return email + detection.GithubNoReplyEmailSuffix
	}
	return email
}

func buildReport(repositories map[string]*repository, top int) report {
	result := report{
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
		Signal:          "Known AI agent author emails disclosed in git history",
		ByEcosystem:     map[string]aggregate{},
		TopRepositories: []repositoryResult{},
	}

	var ranked []*repository
	for _, repo := range repositories {
		addRepository(&result.Overall, repo)
		for ecosystem := range repo.Ecosystems {
			item := result.ByEcosystem[ecosystem]
			addRepository(&item, repo)
			result.ByEcosystem[ecosystem] = item
		}
		if repo.AICommits > 0 {
			ranked = append(ranked, repo)
		}
	}
	finalizeAggregate(&result.Overall)
	for ecosystem, item := range result.ByEcosystem {
		finalizeAggregate(&item)
		result.ByEcosystem[ecosystem] = item
	}

	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].AICommits != ranked[j].AICommits {
			return ranked[i].AICommits > ranked[j].AICommits
		}
		return ranked[i].URL < ranked[j].URL
	})
	if top > len(ranked) {
		top = len(ranked)
	}
	for _, repo := range ranked[:top] {
		ecosystems := make([]string, 0, len(repo.Ecosystems))
		for ecosystem := range repo.Ecosystems {
			ecosystems = append(ecosystems, ecosystem)
		}
		sort.Strings(ecosystems)
		result.TopRepositories = append(result.TopRepositories, repositoryResult{
			URL:               repo.URL,
			Ecosystems:        ecosystems,
			PackageCount:      repo.PackageCount,
			DependentReposMax: repo.DependentReposMax,
			PastYearCommits:   repo.PastYearCommits,
			AICommits:         repo.AICommits,
			AIShare:           ratio(repo.AICommits, repo.PastYearCommits),
			ToolCounts:        repo.ToolCounts,
			LastSyncedAt:      repo.LastSyncedAt.Format(time.RFC3339),
		})
	}

	return result
}

func addRepository(item *aggregate, repo *repository) {
	item.Repositories++
	if !repo.CommitData {
		return
	}
	item.RepositoriesWithData++
	item.PastYearCommits += repo.PastYearCommits
	if repo.AICommits > 0 {
		item.RepositoriesWithAI++
	}
	item.AICommits += repo.AICommits
	if item.ToolCounts == nil {
		item.ToolCounts = map[string]int64{}
	}
	for tool, count := range repo.ToolCounts {
		item.ToolCounts[tool] += count
	}
}

func finalizeAggregate(item *aggregate) {
	item.AIShare = ratio(item.AICommits, item.PastYearCommits)
	if item.ToolCounts == nil {
		item.ToolCounts = map[string]int64{}
	}
}

func ratio(numerator, denominator int64) float64 {
	if denominator == 0 {
		return 0
	}
	return float64(numerator) / float64(denominator)
}
