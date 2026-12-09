class AddSalesModuleToCompanies < ActiveRecord::Migration[7.0]
  def change
    add_column :companies, :sales_module_enabled, :boolean, default: false, null: false
  end
end
