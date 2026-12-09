require "test_helper"

# WCAG 2.x contrast for the marketing palette, read from the stylesheet itself.
class MarketingContrastTest < ActiveSupport::TestCase
  STYLESHEET = Rails.root.join("app/assets/stylesheets/marketing.css")
  NORMAL_TEXT = 4.5
  LARGE_TEXT_OR_UI = 3.0

  BACKGROUNDS = %w[ink panel].freeze

  test "the palette is declared once as custom properties on the marketing root" do
    assert_equal %w[ink panel rule text muted cyan mint mint-hover error warning].sort, palette.keys.sort

    stray = stylesheet.sub(root_rule, "").scan(/#\h{3,8}\b/)
    assert_empty stray, "colours outside the .marketing palette escape this check"
  end

  test "body and secondary text meet 4.5:1 on every surface" do
    %w[text muted].product(BACKGROUNDS).each { |fg, bg| assert_contrast fg, bg, NORMAL_TEXT }
  end

  test "links and their hover state meet 4.5:1 on every surface" do
    %w[cyan mint].product(BACKGROUNDS).each { |fg, bg| assert_contrast fg, bg, NORMAL_TEXT }
  end

  test "button labels meet 4.5:1 on the button and its hover state" do
    assert_contrast "ink", "mint", NORMAL_TEXT
    assert_contrast "ink", "mint-hover", NORMAL_TEXT
  end

  test "form status, error and privacy warning text meet 4.5:1" do
    assert_contrast "mint", "panel", NORMAL_TEXT
    assert_contrast "error", "panel", NORMAL_TEXT
    assert_contrast "warning", "ink", NORMAL_TEXT
  end

  test "the focus indicator and email field border meet 3:1 on every surface" do
    BACKGROUNDS.each { |bg| assert_contrast "mint", bg, LARGE_TEXT_OR_UI }
    assert_contrast "muted", "ink", LARGE_TEXT_OR_UI
  end

  test "large headings meet 3:1 on every surface" do
    BACKGROUNDS.each { |bg| assert_contrast "text", bg, LARGE_TEXT_OR_UI }
  end

  test "the ratio follows the WCAG relative luminance formula" do
    assert_in_delta 21.0, contrast_ratio("#000000", "#ffffff"), 0.001
    assert_in_delta 4.48, contrast_ratio("#777777", "#ffffff"), 0.01
    assert_equal contrast_ratio("#0c1019", "#e0eaf2"), contrast_ratio("#e0eaf2", "#0c1019")
  end

  private
    def assert_contrast(foreground, background, minimum)
      ratio = contrast_ratio(palette.fetch(foreground), palette.fetch(background))
      assert ratio >= minimum,
        format("--marketing-%s (%s) on --marketing-%s (%s) is %.2f:1, needs at least %.1f:1",
          foreground, palette[foreground], background, palette[background], ratio, minimum)
    end

    def contrast_ratio(first, second)
      lighter, darker = [ relative_luminance(first), relative_luminance(second) ].sort.reverse
      (lighter + 0.05) / (darker + 0.05)
    end

    def relative_luminance(hex)
      red, green, blue = hex.delete_prefix("#").scan(/\h{2}/).map do |channel|
        value = channel.to_i(16) / 255.0
        value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055)**2.4
      end
      0.2126 * red + 0.7152 * green + 0.0722 * blue
    end

    def palette
      @palette ||= root_rule.scan(/--marketing-([a-z-]+):\s*(#\h{6})\s*;/i).to_h { |name, hex| [ name, hex.downcase ] }
    end

    def root_rule
      @root_rule ||= stylesheet[/^\.marketing \{[^}]*\}/] or flunk "no .marketing rule in #{STYLESHEET}"
    end

    def stylesheet
      @stylesheet ||= STYLESHEET.read
    end
end
