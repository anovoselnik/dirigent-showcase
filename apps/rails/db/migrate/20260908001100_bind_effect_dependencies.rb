class BindEffectDependencies < ActiveRecord::Migration[8.1]
  def change
    add_column :effect_intents, :dependency_fingerprint, :string, limit: 64
  end
end
