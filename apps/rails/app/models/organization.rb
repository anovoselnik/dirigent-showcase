class Organization < ApplicationRecord
  has_many :memberships, dependent: :destroy
  has_many :users, through: :memberships
  has_many :browser_sessions, dependent: :destroy
  has_many :github_oauth_attempts, dependent: :destroy
  has_one :github_connection, dependent: :destroy
  has_many :discord_oauth_attempts, dependent: :destroy
  has_one :discord_connection, dependent: :destroy
  has_many :discord_notification_targets, dependent: :destroy
  has_many :discord_pull_request_threads, dependent: :destroy
  has_many :notification_intents, dependent: :destroy
  has_many :legacy_history_entries, dependent: :nullify
  has_many :projects, dependent: :destroy
  has_many :repository_bindings, dependent: :destroy
  has_many :resource_monitors, dependent: :destroy
  has_many :worker_sessions, dependent: :destroy
  has_one :organization_status, dependent: :destroy

  normalizes :slug, with: ->(slug) { slug.strip.downcase }

  validates :name, :slug, presence: true
  validates :slug, uniqueness: true, format: { with: /\A[a-z0-9]+(?:-[a-z0-9]+)*\z/ }
end
