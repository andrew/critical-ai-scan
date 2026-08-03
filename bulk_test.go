package main

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCheckpointRoundTrip(t *testing.T) {
	from := time.Date(2025, 7, 30, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 7, 29, 23, 59, 59, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "checkpoint.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := bufio.NewWriter(file)
	record := checkpointRecord{
		Version:            checkpointVersion,
		DetectorVersion:    detectorVersion,
		From:               from.Format(time.RFC3339),
		To:                 to.Format(time.RFC3339),
		SourceLastSyncedAt: "2026-07-30T12:00:00Z",
		Repository: streamRepository{
			URL:             "https://github.com/example/project",
			SourceAvailable: true,
			Summary: periodAggregate{
				Commits: 10,
				Marked:  2,
			},
		},
		Months: map[string]periodAggregate{},
	}
	if err := appendCheckpoint(writer, record); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	records, err := loadCheckpoint(path, from, to, false, false)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := records[record.Repository.URL]
	if !ok {
		t.Fatal("checkpoint did not contain repository")
	}
	if got.Repository.Summary.Marked != 2 {
		t.Fatalf("marked = %d", got.Repository.Summary.Marked)
	}
}

func TestReportFromCheckpointCountsCoverage(t *testing.T) {
	from := time.Date(2025, 7, 30, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 7, 29, 23, 59, 59, 0, time.UTC)
	records := []checkpointRecord{
		{
			Repository: streamRepository{
				URL:             "https://github.com/example/synced",
				SourceAvailable: true,
				Ecosystems:      []string{"npm"},
				Summary: periodAggregate{
					Commits:           10,
					Marked:            2,
					RedMonkCompatible: 1,
				},
			},
			Months: map[string]periodAggregate{},
		},
		{
			Repository: streamRepository{
				URL:             "https://github.com/example/unsynced",
				SourceAvailable: false,
			},
			Months: map[string]periodAggregate{},
		},
	}

	report := reportFromCheckpoint(records, from, to)
	if report.RepositoriesScanned != 1 || report.RepositoriesUnavailable != 1 {
		t.Fatalf("coverage = scanned %d unavailable %d", report.RepositoriesScanned, report.RepositoriesUnavailable)
	}
	if report.Overall.Marked != 2 || report.ByEcosystem["npm"].Marked != 2 {
		t.Fatalf("unexpected aggregates: %#v", report)
	}
}

func TestCanonicalizeCheckpointReusesPreviousRepositoryName(t *testing.T) {
	records := map[string]checkpointRecord{
		"https://github.com/owner/old-name": {
			SourceLastSyncedAt: "2026-07-30T10:00:00Z",
			Repository: streamRepository{
				URL: "https://github.com/owner/old-name",
			},
			Findings: []markedCommit{
				{Repository: "https://github.com/owner/old-name", SHA: "abc"},
			},
		},
	}
	targets := []bulkTarget{
		{
			URL:                "https://github.com/owner/new-name",
			Aliases:            []string{"https://github.com/owner/old-name"},
			SourceLastSyncedAt: "2026-07-30T10:00:00Z",
			Ecosystems:         []string{"npm"},
			PackageCount:       2,
		},
	}

	canonicalizeCheckpoint(records, targets)
	record, ok := records["https://github.com/owner/new-name"]
	if !ok {
		t.Fatal("canonical checkpoint record was not created")
	}
	if record.Findings[0].Repository != "https://github.com/owner/new-name" {
		t.Fatalf("finding repository = %q", record.Findings[0].Repository)
	}
	if record.Repository.PackageCount != 2 {
		t.Fatalf("package count = %d", record.Repository.PackageCount)
	}
}

func TestRefreshCheckpointValidationExcludesHumanAssistedBy(t *testing.T) {
	record := checkpointRecord{
		Repository: streamRepository{
			Summary: periodAggregate{Commits: 3, Marked: 3},
		},
		Months: map[string]periodAggregate{
			"2026-07": {Commits: 3, Marked: 3},
		},
		Findings: []markedCommit{
			{
				Timestamp: "2026-07-01T00:00:00Z",
				Findings: []commitFinding{{
					Tool:   "Jay Satiro",
					Signal: "assisted_trailer",
				}},
			},
			{
				Timestamp: "2026-07-02T00:00:00Z",
				Findings: []commitFinding{{
					Tool:   "Claude Opus 4.6",
					Signal: "assisted_trailer",
				}},
			},
			{
				Timestamp: "2026-07-03T00:00:00Z",
				Findings: []commitFinding{{
					Tool:   "GitHub Copilot (agent)",
					Signal: "agent_identity",
				}},
			},
		},
	}

	refreshCheckpointValidation(&record)

	if record.Repository.Summary.Validated != 2 {
		t.Fatalf("validated = %d, want 2", record.Repository.Summary.Validated)
	}
	if record.Repository.Summary.ValidatedAssistedTrailer != 1 {
		t.Fatalf(
			"validated assisted trailers = %d, want 1",
			record.Repository.Summary.ValidatedAssistedTrailer,
		)
	}
	if record.Months["2026-07"].Validated != 2 {
		t.Fatalf("monthly validated = %d, want 2", record.Months["2026-07"].Validated)
	}
}
