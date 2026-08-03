# frozen_string_literal: true

require "csv"
require "date"
require "json"
require "optparse"

module AIContributions
  PERIOD_FIELDS = %w[
    commits
    validated
    validated_share
    redmonk_compatible
    redmonk_share
    marked
    share
    autonomous
    coauthored
    validated_assisted_trailer
    tool_attribution
    overlap
  ].freeze

  REPOSITORY_FIELDS = %w[
    url
    ecosystems
    package_count
    dependent_repos_max
    source_head
    commits
    validated
    validated_share
    redmonk_compatible
    redmonk_share
    autonomous
    coauthored
    validated_assisted_trailer
    tool_attribution
    autonomous_agent_only
    declared_assistance_only
    autonomous_and_declared_assistance
  ].freeze

  MICROSOFT_MANAGED_GITHUB_OWNERS = %w[
    aspnet
    azure
    azuread
    dotnet
    microsoft
    nuget
  ].freeze

  CHART_SERIES = [
    {
      "key" => "validated",
      "label" => "All explicit signals",
      "color" => "#111827",
    },
    {
      "key" => "declared_assistance",
      "label" => "Declared assistance",
      "color" => "#2563eb",
    },
    {
      "key" => "autonomous",
      "label" => "Autonomous-agent identity",
      "color" => "#b45309",
      "dash" => "8 5",
    },
  ].freeze

  module_function

  def build_dataset(report, critical_packages:, candidate_repositories:, excluded_repositories:, control:)
    repositories = report.fetch("repositories")
    repositories_with_commits = repositories.count { |repository| repository.dig("summary", "commits").positive? }
    repositories_with_signals = repositories.count { |repository| repository.dig("summary", "validated").positive? }
    ranked = repositories.sort_by { |repository| [-repository.dig("summary", "validated"), repository.fetch("url")] }
    top_ten_signals = ranked.first(10).sum { |repository| repository.dig("summary", "validated") }

    {
      "generated_at" => report.fetch("generated_at"),
      "period" => {
        "from" => report.fetch("from"),
        "to" => report.fetch("to"),
      },
      "coverage" => {
        "critical_packages" => critical_packages,
        "candidate_repositories" => candidate_repositories,
        "repositories_scanned" => report.fetch("repositories_scanned"),
        "repositories_unavailable" => candidate_repositories - report.fetch("repositories_scanned"),
        "repositories_with_commits" => repositories_with_commits,
        "repositories_with_validated_signals" => repositories_with_signals,
        "excluded_repositories" => excluded_repositories,
      },
      "methodology" => {
        "source" => "packages.ecosyste.ms critical packages mapped to their GitHub repositories",
        "history" => "temporary filtered bare clones of each current default branch",
        "unit" => "default-branch commits grouped by committer timestamp",
        "merges" => "excluded",
        "headline" => "commits carrying a validated explicit AI identity, co-author, Assisted-By, or tool-attribution signal",
        "does_not_measure" => "all AI use, lines of code, or undisclosed assistance",
        "git_notes" => "not fetched",
        "ecosystem_totals" => "overlap when one repository publishes to more than one ecosystem",
      },
      "overall" => compact_period(report.fetch("overall")),
      "h1_2026" => sum_periods(report.fetch("by_month"), %w[2026-01 2026-02 2026-03 2026-04 2026-05 2026-06]),
      "by_month" => report.fetch("by_month").sort.to_h do |month, period|
        [month, compact_period(period).merge("partial" => %w[2025-07 2026-07].include?(month))]
      end,
      "by_ecosystem" => report.fetch("by_ecosystem").sort.to_h do |ecosystem, period|
        [ecosystem, compact_period(period)]
      end,
      "concentration" => {
        "top_10_validated_commits" => top_ten_signals,
        "top_10_share" => ratio(top_ten_signals, report.dig("overall", "validated")),
      },
      "repository_distribution" => repository_distribution(repositories),
      "nuget_without_microsoft_managed_owners" => nuget_without_microsoft_managed_owners(repositories),
      "top_tools_as_declared" => top_tools(report.dig("overall", "validated_tool_counts")),
      "top_repositories" => ranked.first(30).map { |repository| compact_repository(repository) },
      "redmonk_control" => control,
      "sources" => {
        "critical_packages" => "https://packages.ecosyste.ms",
        "detector" => "https://github.com/chaoss/disclosure",
        "comparison" => "https://redmonk.com/sogrady/2026/07/30/writing-open-source/",
      },
    }
  end

  def compact_period(period)
    add_workflow_split(period.slice(*PERIOD_FIELDS))
  end

  def sum_periods(periods, months)
    totals = PERIOD_FIELDS.to_h { |field| [field, 0] }
    months.each do |month|
      period = periods.fetch(month)
      PERIOD_FIELDS.each do |field|
        next if field.end_with?("_share") || field == "share"

        totals[field] += period.fetch(field)
      end
    end
    totals["validated_share"] = ratio(totals["validated"], totals["commits"])
    totals["redmonk_share"] = ratio(totals["redmonk_compatible"], totals["commits"])
    totals["share"] = ratio(totals["marked"], totals["commits"])
    add_workflow_split(totals)
  end

  def add_workflow_split(period)
    overlap = period.fetch("overlap", 0)
    period.merge(
      "autonomous_agent_only" => period.fetch("autonomous") - overlap,
      "declared_assistance_only" => period.fetch("validated") - period.fetch("autonomous"),
      "autonomous_and_declared_assistance" => overlap,
    )
  end

  def compact_repository(repository)
    summary = repository.fetch("summary")
    {
      "url" => repository.fetch("url"),
      "ecosystems" => repository.fetch("ecosystems", []),
      "package_count" => repository.fetch("package_count", 0),
      "dependent_repos_max" => repository["dependent_repos_max"],
      "source_head" => repository["source_head"],
    }.merge(compact_period(summary))
  end

  def top_tools(counts)
    counts
      .sort_by { |tool, count| [-count, tool] }
      .first(30)
      .map { |tool, count| { "tool" => tool, "commits" => count } }
  end

  def ratio(numerator, denominator)
    return 0.0 if denominator.zero?

    numerator.to_f / denominator
  end

  def repository_distribution(repositories)
    active = repositories.select { |repository| repository.dig("summary", "commits").positive? }
    positive = active.select { |repository| repository.dig("summary", "validated").positive? }
    rates = active.map { |repository| repository.dig("summary", "validated").to_f / repository.dig("summary", "commits") }.sort
    positive_rates = positive.map { |repository| repository.dig("summary", "validated").to_f / repository.dig("summary", "commits") }.sort

    {
      "repositories_with_commits" => active.length,
      "repositories_with_validated_signals" => positive.length,
      "repositories_with_validated_signals_share" => ratio(positive.length, active.length),
      "median_share_all_active" => quantile(rates, 0.5),
      "median_share_signal_positive" => quantile(positive_rates, 0.5),
      "p90_share_all_active" => quantile(rates, 0.9),
      "p95_share_all_active" => quantile(rates, 0.95),
      "repositories_at_or_above_5_percent" => rates.count { |rate| rate >= 0.05 },
      "repositories_at_or_above_10_percent" => rates.count { |rate| rate >= 0.1 },
    }
  end

  def quantile(values, fraction)
    return 0.0 if values.empty?

    position = (values.length - 1) * fraction
    lower = position.floor
    upper = position.ceil
    return values[lower] if lower == upper

    values[lower] + ((values[upper] - values[lower]) * (position - lower))
  end

  def nuget_without_microsoft_managed_owners(repositories)
    nuget = repositories.select { |repository| repository.fetch("ecosystems", []).include?("nuget") }
    remaining = nuget.reject do |repository|
      MICROSOFT_MANAGED_GITHUB_OWNERS.include?(github_owner(repository.fetch("url")))
    end
    original = repository_counts(nuget)
    filtered = repository_counts(remaining)

    {
      "excluded_github_owners" => MICROSOFT_MANAGED_GITHUB_OWNERS,
      "original" => original,
      "remaining" => filtered,
      "excluded_validated_findings_share" => ratio(
        original.fetch("validated") - filtered.fetch("validated"),
        original.fetch("validated"),
      ),
    }
  end

  def github_owner(url)
    url.delete_prefix("https://github.com/").split("/").first.downcase
  end

  def repository_counts(repositories)
    commits = repositories.sum { |repository| repository.dig("summary", "commits") }
    validated = repositories.sum { |repository| repository.dig("summary", "validated") }
    autonomous = repositories.sum { |repository| repository.dig("summary", "autonomous") }
    overlap = repositories.sum { |repository| repository.dig("summary", "overlap") }
    {
      "repositories" => repositories.length,
      "repositories_with_commits" => repositories.count { |repository| repository.dig("summary", "commits").positive? },
      "commits" => commits,
      "validated" => validated,
      "validated_share" => ratio(validated, commits),
      "autonomous" => autonomous,
      "coauthored" => repositories.sum { |repository| repository.dig("summary", "coauthored") },
      "validated_assisted_trailer" => repositories.sum { |repository| repository.dig("summary", "validated_assisted_trailer") },
      "tool_attribution" => repositories.sum { |repository| repository.dig("summary", "tool_attribution") },
      "autonomous_agent_only" => autonomous - overlap,
      "declared_assistance_only" => validated - autonomous,
      "autonomous_and_declared_assistance" => overlap,
    }
  end

  def repositories_csv(report)
    CSV.generate do |csv|
      csv << REPOSITORY_FIELDS
      report.fetch("repositories").sort_by { |repository| repository.fetch("url") }.each do |repository|
        row = compact_repository(repository)
        csv << REPOSITORY_FIELDS.map do |field|
          field == "ecosystems" ? row.fetch(field).join(";") : row[field]
        end
      end
    end
  end

  def monthly_svg(dataset)
    months = dataset.fetch("by_month").sort.drop_while { |_month, period| period.fetch("partial") }
    width = 800
    height = 400
    plot_left = 56.0
    plot_right = 710.0
    plot_top = 96.0
    plot_bottom = 342.0
    plot_width = plot_right - plot_left
    plot_height = plot_bottom - plot_top
    values = months.flat_map do |_month, period|
      CHART_SERIES.map { |series| monthly_series_rate(period, series.fetch("key")) }
    end
    tick_step = chart_tick_step(values.max * 100)
    y_max_percent = [(values.max * 100 / tick_step).ceil * tick_step, tick_step].max
    x_position = lambda do |index|
      plot_left + (plot_width * index / [months.length - 1, 1].max)
    end
    y_position = lambda do |rate|
      plot_bottom - (plot_height * rate * 100 / y_max_percent)
    end
    first_month, first_period = months.first
    last_month, last_period = months.last
    first_declared = monthly_series_rate(first_period, "declared_assistance")
    last_declared = monthly_series_rate(last_period, "declared_assistance")
    first_autonomous = monthly_series_rate(first_period, "autonomous")
    last_autonomous = monthly_series_rate(last_period, "autonomous")
    description = [
      "Monthly shares for all explicit signals, declared assistance, and autonomous-agent identities",
      "from #{Date.strptime(first_month, "%Y-%m").strftime("%B %Y")} through #{Date.strptime(last_month, "%Y-%m").strftime("%B %Y")}.",
      "Declared assistance changes from #{format("%.2f", first_declared * 100)} percent to #{format("%.2f", last_declared * 100)} percent;",
      "autonomous-agent identities change from #{format("%.2f", first_autonomous * 100)} percent to #{format("%.2f", last_autonomous * 100)} percent.",
    ].join(" ")

    svg = [
      %(<?xml version="1.0" encoding="UTF-8"?>),
      %(<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 #{width} #{height}" role="img" aria-labelledby="title desc">),
      %(  <title id="title">Monthly share of commits with explicit AI signals</title>),
      %(  <desc id="desc">#{description}</desc>),
      %(  <rect width="#{width}" height="#{height}" fill="#ffffff"/>),
      %(  <text x="#{plot_left.to_i}" y="28" fill="#111827" font-family="system-ui, sans-serif" font-size="18" font-weight="600">Explicit AI signals on critical open source commits</text>),
    ]

    legend_x = [plot_left, 260.0, 472.0]
    CHART_SERIES.each_with_index do |series, index|
      dash = series["dash"] ? %( stroke-dasharray="#{series.fetch("dash")}") : ""
      svg << %(  <line x1="#{legend_x[index]}" y1="56" x2="#{legend_x[index] + 28}" y2="56" stroke="#{series.fetch("color")}" stroke-width="3"#{dash}/>)
      svg << %(  <text x="#{legend_x[index] + 36}" y="61" fill="#374151" font-family="system-ui, sans-serif" font-size="13">#{series.fetch("label")}</text>)
    end

    (0..y_max_percent).step(tick_step) do |percent|
      y = y_position.call(percent / 100.0)
      svg << %(  <line x1="#{plot_left}" y1="#{y.round(1)}" x2="#{plot_right}" y2="#{y.round(1)}" stroke="#e5e7eb" stroke-width="1"/>)
      svg << %(  <text x="#{plot_left - 10}" y="#{(y + 4).round(1)}" text-anchor="end" fill="#4b5563" font-family="system-ui, sans-serif" font-size="12">#{percent}%</text>)
    end

    svg << %(  <line x1="#{plot_left}" y1="#{plot_bottom}" x2="#{plot_right}" y2="#{plot_bottom}" stroke="#9ca3af" stroke-width="1"/>)

    months.each_with_index do |(month, _period), index|
      date = Date.strptime(month, "%Y-%m")
      x = x_position.call(index)
      label = date.strftime("%b")
      label = "#{label} '#{date.strftime("%y")}" if index.zero? || date.month == 1
      svg << %(  <text x="#{x.round(1)}" y="#{plot_bottom + 24}" text-anchor="middle" fill="#4b5563" font-family="system-ui, sans-serif" font-size="12">#{label}</text>)
    end

    CHART_SERIES.each_with_index do |series, series_index|
      points = months.each_with_index.map do |(_month, period), index|
        [
          x_position.call(index).round(1),
          y_position.call(monthly_series_rate(period, series.fetch("key"))).round(1),
        ]
      end
      dash = series["dash"] ? %( stroke-dasharray="#{series.fetch("dash")}") : ""
      svg << %(  <polyline points="#{points.map { |point| point.join(",") }.join(" ")}" fill="none" stroke="#{series.fetch("color")}" stroke-width="3" stroke-linejoin="round" stroke-linecap="round"#{dash}/>)

      months.each_with_index do |(month, period), index|
        rate = monthly_series_rate(period, series.fetch("key"))
        x, y = points[index]
        date = Date.strptime(month, "%Y-%m").strftime("%B %Y")
        svg << %(  <circle cx="#{x}" cy="#{y}" r="3.5" fill="#ffffff" stroke="#{series.fetch("color")}" stroke-width="2">)
        svg << %(    <title>#{date}, #{series.fetch("label")}: #{format("%.2f%%", rate * 100)}</title>)
        svg << %(  </circle>)
      end

      last_rate = monthly_series_rate(months.last.last, series.fetch("key"))
      last_y = points.last.last + [-8, 12, 4][series_index]
      svg << %(  <text x="#{plot_right + 10}" y="#{last_y.round(1)}" fill="#{series.fetch("color")}" font-family="system-ui, sans-serif" font-size="12" font-weight="600">#{format("%.2f%%", last_rate * 100)}</text>)
    end

    svg << %(</svg>)
    svg.join("\n") + "\n"
  end

  def instruction_adoption_series(report)
    repositories_scanned = report.fetch("repositories_scanned")
    first_additions = Hash.new(0)

    report.fetch("repositories").each do |repository|
      dates = repository.fetch("files", []).filter_map { |file| file["added_committer_at"] }
      next if dates.empty?

      first_additions[dates.min.slice(0, 7)] += 1
    end
    return [] if first_additions.empty?

    month = Date.strptime(first_additions.keys.min, "%Y-%m")
    last_month = Date.strptime(first_additions.keys.max, "%Y-%m")
    cumulative = 0
    series = []

    while month <= last_month
      key = month.strftime("%Y-%m")
      added = first_additions.fetch(key, 0)
      cumulative += added
      series << {
        "month" => key,
        "repositories_added" => added,
        "repositories_cumulative" => cumulative,
        "repository_share" => ratio(cumulative, repositories_scanned),
      }
      month = month.next_month
    end

    series
  end

  def instruction_presence_by_ecosystem(report)
    counts = Hash.new do |hash, ecosystem|
      hash[ecosystem] = {
        "repositories_scanned" => 0,
        "repositories_with_instruction_files" => 0,
      }
    end

    report.fetch("repositories").each do |repository|
      next unless repository.fetch("source_available", false)
      next unless repository.fetch("error", "").empty?

      repository.fetch("ecosystems", []).uniq.each do |ecosystem|
        counts[ecosystem]["repositories_scanned"] += 1
        if repository.fetch("files", []).any?
          counts[ecosystem]["repositories_with_instruction_files"] += 1
        end
      end
    end

    counts.sort.to_h do |ecosystem, ecosystem_counts|
      scanned = ecosystem_counts.fetch("repositories_scanned")
      with_files = ecosystem_counts.fetch("repositories_with_instruction_files")
      [
        ecosystem,
        ecosystem_counts.merge("repository_share" => ratio(with_files, scanned)),
      ]
    end
  end

  def instruction_adoption_svg(report)
    series = instruction_adoption_series(report)
    raise ArgumentError, "instruction report has no dated files" if series.empty?

    width = 800
    height = 420
    plot_left = 56.0
    plot_right = 710.0
    plot_top = 82.0
    plot_bottom = 336.0
    plot_width = plot_right - plot_left
    plot_height = plot_bottom - plot_top
    max_percent = series.map { |point| point.fetch("repository_share") * 100 }.max
    tick_step = chart_tick_step(max_percent)
    y_max_percent = [(max_percent / tick_step).ceil * tick_step, tick_step].max
    x_position = lambda do |index|
      plot_left + (plot_width * index / [series.length - 1, 1].max)
    end
    y_position = lambda do |share|
      plot_bottom - (plot_height * share * 100 / y_max_percent)
    end
    first = series.first
    last = series.last
    first_month = Date.strptime(first.fetch("month"), "%Y-%m").strftime("%B %Y")
    last_month = Date.strptime(last.fetch("month"), "%Y-%m").strftime("%B %Y")
    description = [
      "Cumulative share of #{report.fetch("repositories_scanned")} successfully scanned critical GitHub repositories",
      "whose current heads contain an AI instruction file, grouped by the first surviving file addition in each repository.",
      "The share rises from #{format("%.2f", first.fetch("repository_share") * 100)} percent in #{first_month}",
      "to #{format("%.2f", last.fetch("repository_share") * 100)} percent in #{last_month}.",
      "Deleted files are not represented.",
    ].join(" ")

    svg = [
      %(<?xml version="1.0" encoding="UTF-8"?>),
      %(<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 #{width} #{height}" role="img" aria-labelledby="title desc">),
      %(  <title id="title">Critical repositories with AI instruction files</title>),
      %(  <desc id="desc">#{description}</desc>),
      %(  <rect width="#{width}" height="#{height}" fill="#ffffff"/>),
      %(  <text x="#{plot_left.to_i}" y="28" fill="#111827" font-family="system-ui, sans-serif" font-size="18" font-weight="600">Critical repositories with AI instruction files</text>),
      %(  <text x="#{plot_left.to_i}" y="52" fill="#4b5563" font-family="system-ui, sans-serif" font-size="13">Current files, cumulative by each repository's first surviving addition</text>),
    ]

    (0..y_max_percent).step(tick_step) do |percent|
      y = y_position.call(percent / 100.0)
      svg << %(  <line x1="#{plot_left}" y1="#{y.round(1)}" x2="#{plot_right}" y2="#{y.round(1)}" stroke="#e5e7eb" stroke-width="1"/>)
      svg << %(  <text x="#{plot_left - 10}" y="#{(y + 4).round(1)}" text-anchor="end" fill="#4b5563" font-family="system-ui, sans-serif" font-size="12">#{percent}%</text>)
    end

    svg << %(  <line x1="#{plot_left}" y1="#{plot_bottom}" x2="#{plot_right}" y2="#{plot_bottom}" stroke="#9ca3af" stroke-width="1"/>)

    series.each_with_index do |point, index|
      next unless index.even? || index == series.length - 1

      date = Date.strptime(point.fetch("month"), "%Y-%m")
      label = date.strftime("%b")
      label = "#{label} '#{date.strftime("%y")}" if index.zero? || date.month == 1
      svg << %(  <text x="#{x_position.call(index).round(1)}" y="#{plot_bottom + 24}" text-anchor="middle" fill="#4b5563" font-family="system-ui, sans-serif" font-size="12">#{label}</text>)
    end

    points = series.each_with_index.map do |point, index|
      [
        x_position.call(index).round(1),
        y_position.call(point.fetch("repository_share")).round(1),
      ]
    end
    svg << %(  <polyline points="#{points.map { |point| point.join(",") }.join(" ")}" fill="none" stroke="#2563eb" stroke-width="3" stroke-linejoin="round" stroke-linecap="round"/>)

    series.each_with_index do |point, index|
      x, y = points[index]
      date = Date.strptime(point.fetch("month"), "%Y-%m").strftime("%B %Y")
      repository_count = point.fetch("repositories_cumulative")
      repository_label = repository_count == 1 ? "1 repository" : "#{repository_count} repositories"
      title = [
        date,
        repository_label,
        format("%.2f%%", point.fetch("repository_share") * 100),
      ].join(": ")
      svg << %(  <circle cx="#{x}" cy="#{y}" r="3.5" fill="#ffffff" stroke="#2563eb" stroke-width="2">)
      svg << %(    <title>#{title}</title>)
      svg << %(  </circle>)
    end

    last_y = points.last.last
    svg << %(  <text x="#{plot_right + 10}" y="#{(last_y + 4).round(1)}" fill="#2563eb" font-family="system-ui, sans-serif" font-size="12" font-weight="600">#{format("%.2f%%", last.fetch("repository_share") * 100)}</text>)
    svg << %(  <text x="#{plot_left.to_i}" y="396" fill="#6b7280" font-family="system-ui, sans-serif" font-size="12">Current-head snapshot. Deleted instruction files are not included.</text>)
    svg << %(</svg>)
    svg.join("\n") + "\n"
  end

  def monthly_series_rate(period, key)
    commits = period.fetch("commits")
    return 0.0 if commits.zero?

    count = case key
    when "validated"
      period.fetch("validated")
    when "declared_assistance"
      period.fetch("declared_assistance_only") + period.fetch("autonomous_and_declared_assistance")
    when "autonomous"
      period.fetch("autonomous_agent_only") + period.fetch("autonomous_and_declared_assistance")
    else
      raise ArgumentError, "unknown chart series: #{key}"
    end
    count.to_f / commits
  end

  def chart_tick_step(max_percent)
    return 1 if max_percent <= 6
    return 2 if max_percent <= 12
    return 5 if max_percent <= 30

    10
  end

  def write_dataset(report, output_dir:, critical_packages:, candidate_repositories:, excluded_repositories:, control:, instructions: nil)
    dataset = build_dataset(
      report,
      critical_packages: critical_packages,
      candidate_repositories: candidate_repositories,
      excluded_repositories: excluded_repositories,
      control: control,
    )
    if instructions
      dataset["instruction_presence_by_ecosystem"] = instruction_presence_by_ecosystem(instructions)
    end
    Dir.mkdir(output_dir) unless Dir.exist?(output_dir)
    File.write(File.join(output_dir, "critical-github-summary.json"), JSON.pretty_generate(dataset) + "\n")
    File.write(File.join(output_dir, "critical-github-repositories.csv"), repositories_csv(report))
    File.write(File.join(output_dir, "monthly-disclosure.svg"), monthly_svg(dataset))
    if instructions
      File.write(File.join(output_dir, "instruction-file-adoption.svg"), instruction_adoption_svg(instructions))
    end
    dataset
  end
end

if $PROGRAM_NAME == __FILE__
  options = {
    output_dir: File.expand_path("../data", __dir__),
    critical_packages: 8_605,
    candidate_repositories: 5_707,
    excluded_repositories: ["https://github.com/base/base"],
    control: File.expand_path("../data/redmonk-control.json", __dir__),
    instructions: File.expand_path("../data/critical-github-instructions.json", __dir__),
  }

  OptionParser.new do |parser|
    parser.banner = "Usage: go-run-report-command | ruby generate.rb [options]"
    parser.on("--output-dir PATH") { |path| options[:output_dir] = path }
    parser.on("--critical-packages N", Integer) { |count| options[:critical_packages] = count }
    parser.on("--candidate-repositories N", Integer) { |count| options[:candidate_repositories] = count }
    parser.on("--control PATH") { |path| options[:control] = path }
    parser.on("--instructions PATH") { |path| options[:instructions] = path }
  end.parse!

  report = JSON.parse($stdin.read)
  control = JSON.parse(File.read(options.fetch(:control)))
  instructions = JSON.parse(File.read(options.fetch(:instructions)))
  dataset = AIContributions.write_dataset(
    report,
    output_dir: options.fetch(:output_dir),
    critical_packages: options.fetch(:critical_packages),
    candidate_repositories: options.fetch(:candidate_repositories),
    excluded_repositories: options.fetch(:excluded_repositories),
    control: control,
    instructions: instructions,
  )
  warn "wrote #{dataset.dig("coverage", "repositories_scanned")} repository records"
end
