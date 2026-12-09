require "yaml"

module LegacyImport
  class Manifest
    PATH = Rails.root.join("config/legacy_import.yml")

    attr_reader :version, :tables

    def self.load(path: PATH)
      new(YAML.safe_load_file(path))
    end

    def initialize(document)
      @version = document.fetch("version")
      @approved_at = document.fetch("approved_at")
      @approved_by = document.fetch("approved_by")
      @tables = document.fetch("tables")
    end

    def approved?
      approved_at.present? && approved_by.present? &&
        tables.values.all? { |table| table.fetch("status") == "approved" }
    end

    def table(name)
      tables.fetch(name)
    end

    private

    attr_reader :approved_at, :approved_by
  end
end
