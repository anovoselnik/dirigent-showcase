require Rails.root.join("lib/worker_contract/validation_error")

worker_contract = Rails.root.join("../../contracts/worker/v1/openapi.yaml").expand_path
worker_schema = Committee::Drivers.load_from_file(
  worker_contract.to_s,
  parser_options: { strict_reference_validation: true }
)
worker_validation_options = {
  schema: worker_schema,
  strict: true,
  error_class: WorkerContract::ValidationError,
  accept_request_filter: ->(request) { request.path.start_with?("/worker/v1/") }
}

Rails.application.config.middleware.use(
  Committee::Middleware::RequestValidation,
  worker_validation_options
)
Rails.application.config.middleware.use(
  Committee::Middleware::ResponseValidation,
  worker_validation_options.merge(validate_success_only: false)
)
