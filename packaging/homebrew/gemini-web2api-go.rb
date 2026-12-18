# Unofficial local formula prepared for gemini-web2api-go 4.37.0.
# Not published. Review paths/service config before `brew install --formula`.
class GeminiWeb2apiGo < Formula
  desc "Gemini web to OpenAI-compatible API (unofficial)"
  homepage "https://github.com/zexadev/gemini-web2api-go"
  version "4.37.0"
  license "MIT"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/zexadev/gemini-web2api-go/releases/download/v4.37.0/gemini-web2api-go_v4.37.0_darwin_arm64"
      sha256 "8bcadf9a398c14c20663e7712ccf652775f4a84dacedccdcbf7db92ac6e91f82"
    else
      url "https://github.com/zexadev/gemini-web2api-go/releases/download/v4.37.0/gemini-web2api-go_v4.37.0_darwin_amd64"
      sha256 "6c5088aa96e4839f3a0d59080b01e333d3d87aa199ff99c8f4b734872042d265"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/zexadev/gemini-web2api-go/releases/download/v4.37.0/gemini-web2api-go_v4.37.0_linux_arm64"
      sha256 "e74831b860992c975e861d42a6d2938216d64becfd9513843ce08481399ab80c"
    else
      url "https://github.com/zexadev/gemini-web2api-go/releases/download/v4.37.0/gemini-web2api-go_v4.37.0_linux_amd64"
      sha256 "4a5c6d8545cf8c0ac96d8a2f9278a3719a2aa469c935137bc9af3cb13c8b0afa"
    end
  end

  def install
    bin.install Dir["*"].first => "gemini-web2api-go"
  end

  service do
    run [opt_bin/"gemini-web2api-go", "--config", etc/"gemini-web2api/config.json"]
    keep_alive true
    working_dir var/"gemini-web2api"
    log_path var/"log/gemini-web2api.log"
    error_log_path var/"log/gemini-web2api.log"
  end

  test do
    system "#<built-in function bin>/gemini-web2api-go", "version"
  end
end
