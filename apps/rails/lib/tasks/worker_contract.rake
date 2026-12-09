namespace :worker_contract do
  desc "Validate the canonical worker OpenAPI document"
  task validate: :environment do
    contract_path = Rails.root.join("../../contracts/worker/v1/openapi.yaml").expand_path
    Committee::Drivers.load_from_file(
      contract_path.to_s,
      parser_options: { strict_reference_validation: true }
    )
    puts "Validated #{contract_path}"
  end
end
