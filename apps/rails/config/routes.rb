Rails.application.routes.draw do
  get "up" => "rails/health#show", as: :rails_health_check
  get "ready", to: "readiness#show", as: :readiness
  get "metrics", to: "metrics#show", as: :metrics
  post "github/webhooks", to: "github_webhooks#create", as: :github_webhooks

  namespace :worker do
    namespace :v1 do
      post "github/read-authorization", to: "github_read_authorizations#create"
      post "repository-connections", to: "repository_connections#create"
      post "machine-login-requests", to: "machine_login_requests#create"
      post "machine-login-requests/exchange", to: "machine_login_requests#exchange"
      delete "machine-login-requests", to: "machine_login_requests#destroy"
      get "machine-login", to: "machine_logins#show"
      delete "machine-login", to: "machine_logins#destroy"
      resources :sessions, only: :create
      post "sessions/:session_id/release", to: "sessions#release"
      get "sessions/:session_id/tasks", to: "task_controls#show"
      post "sessions/:session_id/task-requests", to: "task_controls#create"
      post "sessions/:session_id/events", to: "task_controls#events"
      post "sessions/:session_id/task-reports", to: "task_controls#report"
      post "sessions/:session_id/controller-authorization", to: "task_controls#authorization"
      post "sessions/:session_id/heartbeats", to: "heartbeats#create", as: :session_heartbeats
    end
  end

  match "*retired_path", to: "retired_worker_protocols#show", via: :all, format: false,
    constraints: RetiredWorkerProtocol

  resource :machine_login_confirmation, path: "machine-login", only: %i[show create update]

  get "sign_in", to: "sessions#new"
  resource :session, only: %i[create destroy]
  resource :current_organization, only: :update
  get "activity", to: "dashboard#activity"
  get "workers", to: "dashboard#workers"
  resources :browser_sessions, path: "settings/sessions", only: %i[index destroy]
  resources :machine_logins, path: "settings/machine-logins", only: :destroy

  resources :integrations, only: :index

  get "integrations/github", to: "github_connections#show", as: :github_connection
  post "integrations/github/oauth", to: "github_connections#oauth_start", as: :github_connection_oauth_start
  get "integrations/github/oauth/callback", to: "github_connections#oauth_callback", as: :github_connection_oauth_callback
  delete "integrations/github", to: "github_connections#destroy"
  get "integrations/github/repositories", to: "github_repositories#index", as: :github_repositories

  get "integrations/discord", to: "discord_connections#show", as: :discord_connection
  post "integrations/discord/oauth", to: "discord_connections#oauth_start", as: :discord_connection_oauth_start
  get "integrations/discord/oauth/callback", to: "discord_connections#oauth_callback",
    as: :discord_connection_oauth_callback
  delete "integrations/discord", to: "discord_connections#destroy"

  resources :projects, only: %i[index show create edit update] do
    resources :workers, only: %i[index show], controller: "worker_sessions" do
      post :handoff, on: :member
    end
    resource :task_request, only: :create
    resource :discord_notification_target, path: "discord", only: %i[edit update] do
      post :test
    end
  end

  get "dashboard", to: "dashboard#show", as: :dashboard
  resource :waitlist, only: :create
  get "privacy", to: "marketing#privacy", as: :privacy
  get "robots.txt", to: "marketing#robots", as: :robots, format: false
  get "sitemap.xml", to: "marketing#sitemap", as: :sitemap, format: false
  root "marketing#show"
end
