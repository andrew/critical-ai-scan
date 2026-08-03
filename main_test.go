package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteJSONReportToFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	value := map[string]string{"signal": "repository instructions"}

	if err := writeJSONReport(path, value); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["signal"] != value["signal"] {
		t.Fatalf("report = %#v", got)
	}
}

func TestNormalizeRepositoryURL(t *testing.T) {
	got := normalizeRepositoryURL("http://www.GitHub.com/Owner/Repo.git/")
	want := "https://github.com/owner/repo"
	if got != want {
		t.Fatalf("normalizeRepositoryURL() = %q, want %q", got, want)
	}
}

func TestNormalizeRepositoryURLPreservesRepositoryQuery(t *testing.T) {
	got := normalizeRepositoryURL("https://gitbox.apache.org/repos/asf?p=commons-cli")
	want := "https://gitbox.apache.org/repos/asf?p=commons-cli"
	if got != want {
		t.Fatalf("normalizeRepositoryURL() = %q, want %q", got, want)
	}
}

func TestNormalizeRepositoryURLRemovesGitHubSubpath(t *testing.T) {
	got := normalizeRepositoryURL("https://github.com/googlecloudplatform/elixir-google-api/tree/master/clients/gax")
	want := "https://github.com/googlecloudplatform/elixir-google-api"
	if got != want {
		t.Fatalf("normalizeRepositoryURL() = %q, want %q", got, want)
	}
}

func TestNormalizeRepositoryURLRejectsGitHubOwner(t *testing.T) {
	if got := normalizeRepositoryURL("https://github.com/oracle"); got != "" {
		t.Fatalf("normalizeRepositoryURL() = %q, want empty", got)
	}
}

func TestNormalizeDetectorEmailRestoresGitHubNoReplySuffix(t *testing.T) {
	got := normalizeDetectorEmail("198982749+Copilot", "https://github.com")
	want := "198982749+copilot@users.noreply.github.com"
	if got != want {
		t.Fatalf("normalizeDetectorEmail() = %q, want %q", got, want)
	}
}

func TestLoadPackagesCanonicalizesPreviousRepositoryNames(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "packages.json"), packageCache{
		Packages: []packageRecord{
			{
				PURL:          "pkg:conda/async-timeout",
				Ecosystem:     "conda",
				RepositoryURL: "https://github.com/aio-libs/async_timeout",
			},
			{
				PURL:          "pkg:pypi/async-timeout",
				Ecosystem:     "pypi",
				RepositoryURL: "https://github.com/aio-libs/async-timeout",
				RepoMetadata: packageRepoMetadata{
					HTMLURL:       "https://github.com/aio-libs/async-timeout",
					PreviousNames: []string{"aio-libs/async_timeout"},
				},
			},
		},
	})

	repositories, err := loadPackages(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(repositories) != 1 {
		t.Fatalf("repositories = %d, want 1", len(repositories))
	}
	repo := repositories["https://github.com/aio-libs/async-timeout"]
	if repo == nil || repo.PackageCount != 2 {
		t.Fatalf("canonical repository = %#v", repo)
	}
	if !repo.Aliases["https://github.com/aio-libs/async_timeout"] {
		t.Fatalf("aliases = %#v", repo.Aliases)
	}
	if !repo.Ecosystems["conda"] || !repo.Ecosystems["pypi"] {
		t.Fatalf("ecosystems = %#v", repo.Ecosystems)
	}
}

func TestLoadPackagesDoesNotReplaceCurrentURLWithStaleMetadata(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "packages.json"), packageCache{
		Packages: []packageRecord{
			{
				PURL:          "pkg:npm/flat-cache",
				Ecosystem:     "npm",
				RepositoryURL: "https://github.com/jaredwray/cacheable",
				RepoMetadata: packageRepoMetadata{
					HTMLURL:       "https://github.com/jaredwray/flat-cache",
					PreviousNames: []string{"royriojas/flat-cache"},
				},
			},
		},
	})

	repositories, err := loadPackages(dir)
	if err != nil {
		t.Fatal(err)
	}
	if repositories["https://github.com/jaredwray/cacheable"] == nil {
		t.Fatalf("repositories = %#v", repositories)
	}
	if repositories["https://github.com/jaredwray/flat-cache"] != nil {
		t.Fatalf("stale metadata replaced current URL: %#v", repositories)
	}
}

func TestLoadCommitsMapsPreviousNameToCanonicalRepository(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "old-name.json"), commitRecord{
		FullName:             "owner/old-name",
		PastYearTotalCommits: 20,
		PastYearCommitters:   []authorRecord{{Email: "198982749+Copilot", Count: 3}},
		LastSyncedAt:         "2026-07-30T10:00:00Z",
		CommitsURL:           "https://commits.ecosyste.ms/old-name/commits",
		Host:                 hostRecord{URL: "https://github.com"},
	})
	repositories := map[string]*repository{
		"https://github.com/owner/new-name": {
			URL:          "https://github.com/owner/new-name",
			Aliases:      map[string]bool{"https://github.com/owner/old-name": true},
			Ecosystems:   map[string]bool{"npm": true},
			ToolCounts:   map[string]int64{},
			PackageCount: 1,
		},
	}

	if _, _, err := loadCommits(dir, repositories); err != nil {
		t.Fatal(err)
	}
	repo := repositories["https://github.com/owner/new-name"]
	if !repo.CommitData || repo.PastYearCommits != 20 || repo.AICommits != 3 {
		t.Fatalf("canonical repository data = %#v", repo)
	}
}

func TestLoadCommitsCountsKnownAgentAuthors(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "repo.json"), commitRecord{
		FullName:             "owner/repo",
		PastYearTotalCommits: 20,
		PastYearCommitters: []authorRecord{
			{Email: "198982749+Copilot", Count: 3},
			{Email: "human@example.com", Count: 17},
		},
		LastSyncedAt: "2026-07-30T10:00:00Z",
		Host:         hostRecord{URL: "https://github.com"},
	})

	repositories := map[string]*repository{
		"https://github.com/owner/repo": {
			URL:          "https://github.com/owner/repo",
			Ecosystems:   map[string]bool{"npm": true},
			ToolCounts:   map[string]int64{},
			PackageCount: 1,
		},
	}

	files, nulls, err := loadCommits(dir, repositories)
	if err != nil {
		t.Fatal(err)
	}
	repo := repositories["https://github.com/owner/repo"]
	if files != 1 || nulls != 0 {
		t.Fatalf("cache counts = %d/%d, want 1/0", files, nulls)
	}
	if repo.AICommits != 3 {
		t.Fatalf("AI commits = %d, want 3", repo.AICommits)
	}
	if repo.ToolCounts["GitHub Copilot (agent)"] != 3 {
		t.Fatalf("Copilot commits = %d, want 3", repo.ToolCounts["GitHub Copilot (agent)"])
	}
}

func TestLoadCommitsKeepsNewestCachedRepositoryRecord(t *testing.T) {
	dir := t.TempDir()
	base := commitRecord{
		FullName:   "owner/repo",
		CommitsURL: "https://commits.ecosyste.ms/repo/commits",
		Host:       hostRecord{URL: "https://github.com"},
	}
	older := base
	older.PastYearTotalCommits = 10
	older.PastYearCommitters = []authorRecord{{Email: "198982749+Copilot", Count: 1}}
	older.LastSyncedAt = "2026-07-20T10:00:00Z"
	writeJSON(t, filepath.Join(dir, "a-older.json"), older)

	newer := base
	newer.PastYearTotalCommits = 20
	newer.PastYearCommitters = []authorRecord{{Email: "198982749+Copilot", Count: 3}}
	newer.LastSyncedAt = "2026-07-30T10:00:00Z"
	writeJSON(t, filepath.Join(dir, "b-newer.json"), newer)

	repositories := map[string]*repository{
		"https://github.com/owner/repo": {
			URL:          "https://github.com/owner/repo",
			Ecosystems:   map[string]bool{"npm": true},
			ToolCounts:   map[string]int64{},
			PackageCount: 1,
		},
	}
	if _, _, err := loadCommits(dir, repositories); err != nil {
		t.Fatal(err)
	}
	repo := repositories["https://github.com/owner/repo"]
	if repo.PastYearCommits != 20 || repo.AICommits != 3 {
		t.Fatalf("latest repository data = commits %d AI %d", repo.PastYearCommits, repo.AICommits)
	}
}

func TestBuildReportDeduplicatesRepositories(t *testing.T) {
	repositories := map[string]*repository{
		"https://github.com/owner/repo": {
			URL:             "https://github.com/owner/repo",
			Ecosystems:      map[string]bool{"npm": true, "rubygems": true},
			PackageCount:    2,
			CommitData:      true,
			PastYearCommits: 10,
			AICommits:       2,
			ToolCounts:      map[string]int64{"Claude": 2},
		},
	}

	result := buildReport(repositories, 10)
	if result.Overall.Repositories != 1 || result.Overall.PastYearCommits != 10 {
		t.Fatalf("overall = %#v", result.Overall)
	}
	if result.ByEcosystem["npm"].AICommits != 2 {
		t.Fatalf("npm = %#v", result.ByEcosystem["npm"])
	}
	if result.ByEcosystem["rubygems"].AICommits != 2 {
		t.Fatalf("rubygems = %#v", result.ByEcosystem["rubygems"])
	}
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
