module Dependencies
  module Links
    class Invalid < StandardError; end
    RESOURCE = /(issue|pull_request):([1-9][0-9]{0,8})/
    POLICIES = %w[succeeded ready merged].freeze

    def self.configured(text)
      lines = text.to_s.lines.map(&:strip).reject(&:blank?)
      raise Invalid, "At most 100 dependency links are supported" if lines.length > 100
      normalize(lines.map do |line|
        match = line.match(/\A#{RESOURCE}\s*->\s*#{RESOURCE}(?:\s+(succeeded|ready|merged))?\z/)
        raise Invalid, "Use issue:12 -> pull_request:34 succeeded (or ready/merged)" unless match
        link(match[1], match[2], match[3], match[4], match[5])
      end)
    end

    def self.normalize(links)
      unique = links.uniq
      pairs = unique.group_by { |item| item.values_at("prerequisite", "dependent") }
      raise Invalid, "Conflicting policies for the same dependency; choose one policy per link" if pairs.any? { |_pair, items| items.length > 1 }
      unique
    end

    def self.link(from_kind, from_number, to_kind, to_number, policy)
      policy ||= from_kind == "pull_request" ? "ready" : "succeeded"
      raise Invalid, "Issue prerequisites support only succeeded" if from_kind == "issue" && policy != "succeeded"
      { "prerequisite" => { "kind" => from_kind, "number" => from_number.to_i },
        "dependent" => { "kind" => to_kind, "number" => to_number.to_i }, "policy" => policy }
    end
  end
end
