class Project < ApplicationRecord
  DEVELOPMENT_MODES = %w[automatic supervised observation_only].freeze
  validates :development_mode, inclusion: { in: DEVELOPMENT_MODES }

  before_update :advance_development_policy, if: :development_policy_changed?
  ALLOWED_EFFECT_KINDS = (Effects::Payload::KINDS + %w[reply_feedback request_guidance retry_ci update_pull_request rebase_pull_request]).freeze

  belongs_to :execution_session, class_name: "WorkerSession", optional: true
  before_validation :assign_writable_repository
  validates :writable_repository_id, uniqueness: { message: "already has a write-enabled project; use observation-only mode" }, allow_nil: true

  belongs_to :organization
  belongs_to :created_by, class_name: "User"
  has_one :repository_binding, dependent: :destroy
  has_many :resource_dependencies, dependent: :destroy
  has_many :publications, dependent: :destroy
  has_many :tasks, dependent: :destroy
  has_many :resource_monitors, dependent: :destroy
  has_one :discord_notification_target, dependent: :destroy
  has_many :notification_intents, dependent: :destroy
  has_many :legacy_history_entries, dependent: :nullify
  has_many :discord_pull_request_threads, dependent: :destroy
  has_many :worker_sessions, dependent: :destroy

  after_update :refresh_selection, if: -> { saved_change_to_development_mode? || saved_change_to_selection_policy? || saved_change_to_effect_policy? && saved_change_to_effect_policy.map { |policy| policy["branch_update"] }.uniq.length > 1 }

  after_update :replace_dependencies, if: :saved_change_to_dependency_links?
  validate :valid_dependencies

  validates :name, presence: true
  validate :valid_effect_policy
  validate :valid_selection_policy

  def excluded_authors_text
    selection_policy.fetch("excluded_authors", []).join("\n")
  end

  def excluded_authors_text=(value)
    self.selection_policy = selection_policy.merge("excluded_authors" => normalize_exclusions(value))
  end

  def excluded_labels_text
    selection_policy.fetch("excluded_labels", []).join("\n")
  end

  def excluded_labels_text=(value)
    self.selection_policy = selection_policy.merge("excluded_labels" => normalize_exclusions(value))
  end

  Effects::MaintenanceAuthority::LISTS.each do |field|
    define_method("#{field}_text") { effect_policy.fetch(field, []).join("\n") }
    define_method("#{field}_text=") do |value|
      self.effect_policy = effect_policy.merge(field => value.to_s.lines.map(&:strip).reject(&:blank?).uniq)
    end
  end

  %w[strategy conflicts max_attempts timeout_seconds].each do |field|
    define_method("branch_update_#{field}") { Effects::BranchUpdatePolicy.effective(self)[field] }
    define_method("branch_update_#{field}=") do |value|
      value = Integer(value, exception: false) if field.in?(%w[max_attempts timeout_seconds])
      self.effect_policy = effect_policy.merge("branch_update" => effect_policy.fetch("branch_update", {}).merge(field => value))
    end
  end

  def branch_update_owned_pull_requests_text
    Effects::BranchUpdatePolicy.effective(self)["owned_pull_requests"].join("\n")
  end

  def branch_update_owned_pull_requests_text=(value)
    numbers = value.to_s.split(/[\s,]+/).reject(&:blank?).map { |n| Integer(n, exception: false) }.uniq
    self.effect_policy = effect_policy.merge("branch_update" => effect_policy.fetch("branch_update", {}).merge("owned_pull_requests" => numbers))
  end

  def publication_readiness
    Effects::PublicationPolicy.effective(self)["readiness"]
  end

  def publication_readiness=(value)
    self.effect_policy = effect_policy.merge("publication" => effect_policy.fetch("publication", {}).merge("readiness" => value))
  end

  def shadow_evidence_sha256
    effect_policy["shadow_evidence_sha256"]
  end

  def shadow_evidence_sha256=(value)
    self.effect_policy = effect_policy.merge("shadow_evidence_sha256" => value.to_s.strip)
  end

  def effect_pull_requests_text
    effect_policy.fetch("pull_requests", []).join("\n")
  end

  def effect_pull_requests_text=(value)
    self.effect_policy = effect_policy.merge("pull_requests" => value.to_s.split(/[\s,]+/).reject(&:blank?).map { |item| Integer(item, exception: false) }.uniq)
  end

  def effect_allowed?(kind)
    return false if development_mode == "observation_only"
    return true if development_mode == "automatic" && kind.in?(%w[repair_pull_request resolve_bot_thread reply_feedback request_guidance retry_ci update_pull_request rebase_pull_request promote_pull_request])
    effect_policy["enabled"] == true && effect_policy.fetch("allowed_kinds", []).include?(kind)
  end

  def configure_effects(enabled:, allowed_kinds:)
    effect_kinds = Array(allowed_kinds) & ALLOWED_EFFECT_KINDS
    enabled = ActiveModel::Type::Boolean.new.cast(enabled)
    self.effect_policy = effect_policy.merge(
      "enabled" => enabled,
      "allowed_kinds" => enabled ? effect_kinds : []
    )
  end

  def dependency_links_text
    @dependency_links_text || dependency_links.map do |link|
      "#{link['prerequisite']['kind']}:#{link['prerequisite']['number']} -> #{link['dependent']['kind']}:#{link['dependent']['number']} #{link['policy']}"
    end.join("\n")
  end

  def dependency_links_text=(value)
    @dependency_links_text = value.to_s
    self.dependency_links = Dependencies::Links.configured(value)
    @dependency_parse_error = nil
  rescue Dependencies::Links::Invalid => error
    @dependency_parse_error = error.message
  end

  def writable_repository_key(binding, mode: development_mode)
    mode == "observation_only" || !binding ? nil : "#{binding.provider}:#{binding.provider_repository_id}"
  end

  private

  def assign_writable_repository
    current = self.class.lock.find(id) if persisted?
    mode = will_save_change_to_development_mode? || !current ? development_mode : current.development_mode
    binding = persisted? ? RepositoryBinding.find_by(project_id: id) : repository_binding
    self.writable_repository_id = writable_repository_key(binding, mode: mode)
  end

  def development_policy_changed?
    return true if will_save_change_to_development_mode?
    return false unless development_mode.present? && will_save_change_to_effect_policy?
    effect_policy_change.map { |policy| policy.slice("branch_update", "publication") }.uniq.length > 1
  end

  def advance_development_policy
    self.development_policy_version += 1
  end

  def valid_dependencies
    raise Dependencies::Links::Invalid, @dependency_parse_error if @dependency_parse_error
    Dependencies::Graph.check_cycles!(dependency_links)
  rescue Dependencies::Links::Invalid => error
    errors.add(:dependency_links_text, error.message)
  end

  def replace_dependencies
    Dependencies::Replace.call(project: self, links: dependency_links)
  rescue Dependencies::Links::Invalid => error
    errors.add(:dependency_links_text, error.message)
    raise ActiveRecord::RecordInvalid, self
  end

  def refresh_selection
    return unless repository_binding
    resource_monitors.where(resource_kind: "pull_request").find_each do |monitor|
      RepositoryEvents::Record.call(repository_binding: repository_binding,
        source: "manual", event_type: "policy_changed", action: "changed",
        resource_kind: "pull_request", resource_number: monitor.resource_number,
        head_sha: nil, metadata: {})
    end
  end

  def normalize_exclusions(value)
    value.to_s.lines.map(&:strip).reject(&:empty?).uniq
  end

  def valid_selection_policy
    return if RepositoryMonitoring::Selection.valid?(selection_policy)
    unless selection_policy.is_a?(Hash)
      errors.add(:base, "Observation exclusions must provide author and label lists.")
      return
    end
    errors.add(:base, "Observation exclusions accept at most 100 unique entries per field, with 1–100 characters each.")
    errors.add(:excluded_authors_text, "must use GitHub logins: letters, digits, underscores, hyphens, or [bot].") unless
      RepositoryMonitoring::Selection.valid?("excluded_authors" => selection_policy["excluded_authors"], "excluded_labels" => [])
    errors.add(:excluded_labels_text, "must contain one label per line, up to 100 labels of 100 characters each.") unless
      RepositoryMonitoring::Selection.valid?("excluded_authors" => [], "excluded_labels" => selection_policy["excluded_labels"])
  end

  def valid_effect_policy
    return if effect_policy.is_a?(Hash) && [ true, false ].include?(effect_policy["enabled"]) &&
      effect_policy["allowed_kinds"].is_a?(Array) &&
      (effect_policy["allowed_kinds"] - ALLOWED_EFFECT_KINDS).empty? &&
      effect_policy.fetch("pull_requests", []).is_a?(Array) && effect_policy.fetch("pull_requests", []).length <= 100 &&
      effect_policy.fetch("pull_requests", []).all? { |number| number.is_a?(Integer) && number.positive? } &&
      Effects::MaintenanceAuthority.valid_policy?(effect_policy, automatic: development_mode == "automatic") &&
      Effects::PublicationPolicy.valid?(effect_policy.fetch("publication", {}))

    errors.add(:effect_policy, "must use supported effects and valid publication and branch-update policies; AI conflicts need 1–10 attempts and 1–1800 seconds, and ownership needs positive PR numbers")
  end
end
