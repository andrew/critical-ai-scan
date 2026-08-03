# frozen_string_literal: true

require "minitest/autorun"
require_relative "generate"

class AIContributionsTest < Minitest::Test
  def period(commits:, validated:, redmonk:, marked: validated, autonomous: 0, coauthored: 0, assisted: 0, attribution: 0, overlap: 0)
    {
      "commits" => commits,
      "validated" => validated,
      "validated_share" => commits.zero? ? 0.0 : validated.to_f / commits,
      "redmonk_compatible" => redmonk,
      "redmonk_share" => commits.zero? ? 0.0 : redmonk.to_f / commits,
      "marked" => marked,
      "share" => commits.zero? ? 0.0 : marked.to_f / commits,
      "autonomous" => autonomous,
      "coauthored" => coauthored,
      "validated_assisted_trailer" => assisted,
      "tool_attribution" => attribution,
      "overlap" => overlap,
      "validated_tool_counts" => {},
    }
  end

  def repository(url, summary, ecosystems: ["npm"])
    {
      "url" => url,
      "ecosystems" => ecosystems,
      "package_count" => 2,
      "dependent_repos_max" => 12,
      "source_head" => "abc123",
      "summary" => summary,
    }
  end

  def report
    months = %w[2026-01 2026-02 2026-03 2026-04 2026-05 2026-06].to_h do |month|
      [month, period(commits: 10, validated: 2, redmonk: 1, coauthored: 1, assisted: 1)]
    end
    overall = period(commits: 100, validated: 25, redmonk: 10)
    overall["validated_tool_counts"] = { "Claude Code" => 20, "Cursor" => 5 }

    {
      "generated_at" => "2026-07-30T20:00:00Z",
      "from" => "2025-07-30T00:00:00Z",
      "to" => "2026-07-29T23:59:59Z",
      "repositories_scanned" => 2,
      "overall" => overall,
      "by_month" => months.merge(
        "2025-07" => period(commits: 20, validated: 1, redmonk: 1),
        "2026-07" => period(commits: 20, validated: 12, redmonk: 3),
      ),
      "by_ecosystem" => { "npm" => overall },
      "repositories" => [
        repository("https://github.com/example/two", period(commits: 40, validated: 5, redmonk: 3)),
        repository("https://github.com/example/one", period(commits: 60, validated: 20, redmonk: 7)),
      ],
    }
  end

  def instruction_report
    {
      "repositories_scanned" => 4,
      "repositories" => [
        {
          "url" => "https://github.com/example/one",
          "files" => [
            { "added_committer_at" => "2025-03-12T10:00:00Z" },
            { "added_committer_at" => "2025-05-01T10:00:00Z" },
          ],
        },
        {
          "url" => "https://github.com/example/two",
          "files" => [
            { "added_committer_at" => "2025-05-20T10:00:00Z" },
          ],
        },
        { "url" => "https://github.com/example/three", "files" => [] },
        { "url" => "https://github.com/example/four", "files" => [] },
      ],
    }
  end

  def instruction_ecosystem_report
    {
      "repositories" => [
        {
          "url" => "https://github.com/example/one",
          "source_available" => true,
          "ecosystems" => ["npm"],
          "files" => [{ "kind" => "agents_md" }],
        },
        {
          "url" => "https://github.com/example/two",
          "source_available" => true,
          "ecosystems" => ["maven", "npm", "npm"],
          "files" => [{ "kind" => "claude_md" }],
        },
        {
          "url" => "https://github.com/example/three",
          "source_available" => true,
          "ecosystems" => ["npm"],
          "files" => [],
        },
        {
          "url" => "https://github.com/example/failed",
          "source_available" => true,
          "error" => "clone failed",
          "ecosystems" => ["maven"],
          "files" => [],
        },
      ],
    }
  end

  def test_builds_coverage_h1_and_rankings
    dataset = AIContributions.build_dataset(
      report,
      critical_packages: 10,
      candidate_repositories: 3,
      excluded_repositories: ["https://github.com/example/excluded"],
      control: { "repositories" => 15 },
    )

    assert_equal 1, dataset.dig("coverage", "repositories_unavailable")
    assert_equal 2, dataset.dig("coverage", "repositories_with_validated_signals")
    assert_equal 60, dataset.dig("h1_2026", "commits")
    assert_equal 12, dataset.dig("h1_2026", "validated")
    assert_in_delta 0.2, dataset.dig("h1_2026", "validated_share")
    assert_equal 12, dataset.dig("h1_2026", "declared_assistance_only")
    assert dataset.dig("by_month", "2025-07", "partial")
    refute dataset.dig("by_month", "2026-01", "partial")
    assert_equal "https://github.com/example/one", dataset.dig("top_repositories", 0, "url")
    assert_equal({ "tool" => "Claude Code", "commits" => 20 }, dataset.dig("top_tools_as_declared", 0))
  end

  def test_repository_csv_is_sorted_and_keeps_source_heads
    rows = CSV.parse(AIContributions.repositories_csv(report), headers: true)

    assert_equal "https://github.com/example/one", rows.first.fetch("url")
    assert_equal "abc123", rows.first.fetch("source_head")
    assert_equal "0.3333333333333333", rows.first.fetch("validated_share")
  end

  def test_splits_workflows_without_double_counting
    split = AIContributions.compact_period(
      period(commits: 20, validated: 8, redmonk: 5, autonomous: 3, overlap: 1),
    )

    assert_equal 2, split.fetch("autonomous_agent_only")
    assert_equal 5, split.fetch("declared_assistance_only")
    assert_equal 1, split.fetch("autonomous_and_declared_assistance")
    assert_equal 8, split.values_at(
      "autonomous_agent_only",
      "declared_assistance_only",
      "autonomous_and_declared_assistance",
    ).sum
  end

  def test_calculates_repository_distribution
    repositories = [
      repository("https://github.com/example/zero", period(commits: 10, validated: 0, redmonk: 0)),
      repository("https://github.com/example/five", period(commits: 20, validated: 1, redmonk: 1)),
      repository("https://github.com/example/half", period(commits: 10, validated: 5, redmonk: 5)),
    ]

    distribution = AIContributions.repository_distribution(repositories)

    assert_equal 3, distribution.fetch("repositories_with_commits")
    assert_equal 2, distribution.fetch("repositories_with_validated_signals")
    assert_in_delta 0.275, distribution.fetch("median_share_signal_positive")
    assert_equal 2, distribution.fetch("repositories_at_or_above_5_percent")
    assert_equal 1, distribution.fetch("repositories_at_or_above_10_percent")
  end

  def test_calculates_nuget_owner_sensitivity
    repositories = [
      repository(
        "https://github.com/dotnet/runtime",
        period(commits: 100, validated: 20, redmonk: 20),
        ecosystems: ["nuget"],
      ),
      repository(
        "https://github.com/example/library",
        period(commits: 100, validated: 2, redmonk: 2),
        ecosystems: ["nuget"],
      ),
    ]

    result = AIContributions.nuget_without_microsoft_managed_owners(repositories)

    assert_equal 22, result.dig("original", "validated")
    assert_equal 2, result.dig("remaining", "validated")
    assert_in_delta 0.02, result.dig("remaining", "validated_share")
  end

  def test_generates_accessible_monthly_workflow_chart
    dataset = AIContributions.build_dataset(
      report,
      critical_packages: 10,
      candidate_repositories: 3,
      excluded_repositories: [],
      control: {},
    )

    svg = AIContributions.monthly_svg(dataset)

    assert_includes svg, %(<title id="title">Monthly share of commits with explicit AI signals</title>)
    assert_includes svg, "from January 2026 through July 2026"
    assert_includes svg, "Declared assistance"
    assert_includes svg, "Autonomous-agent identity"
    assert_includes svg, "January 2026, All explicit signals: 20.00%"
    assert_equal 3, svg.scan("<polyline").length
    assert_equal 21, svg.scan("<circle").length
  end

  def test_counts_each_repository_from_its_first_current_instruction_file
    series = AIContributions.instruction_adoption_series(instruction_report)

    assert_equal %w[2025-03 2025-04 2025-05], series.map { |point| point.fetch("month") }
    assert_equal [1, 0, 1], series.map { |point| point.fetch("repositories_added") }
    assert_equal [1, 1, 2], series.map { |point| point.fetch("repositories_cumulative") }
    assert_equal [0.25, 0.25, 0.5], series.map { |point| point.fetch("repository_share") }
  end

  def test_generates_accessible_instruction_adoption_chart
    svg = AIContributions.instruction_adoption_svg(instruction_report)

    assert_includes svg, %(<title id="title">Critical repositories with AI instruction files</title>)
    assert_includes svg, "from 25.00 percent in March 2025 to 50.00 percent in May 2025"
    assert_includes svg, "Deleted files are not represented"
    assert_includes svg, "May 2025: 2 repositories: 50.00%"
    assert_equal 1, svg.scan("<polyline").length
    assert_equal 3, svg.scan("<circle").length
  end

  def test_calculates_instruction_presence_by_ecosystem
    presence = AIContributions.instruction_presence_by_ecosystem(instruction_ecosystem_report)

    assert_equal 1, presence.dig("maven", "repositories_scanned")
    assert_equal 1, presence.dig("maven", "repositories_with_instruction_files")
    assert_equal 3, presence.dig("npm", "repositories_scanned")
    assert_equal 2, presence.dig("npm", "repositories_with_instruction_files")
    assert_in_delta 2.0 / 3.0, presence.dig("npm", "repository_share")
  end
end
