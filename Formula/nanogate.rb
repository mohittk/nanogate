class Nanogate < Formula
  desc "Local-first LLM proxy with budget, privacy, and loop protections"
  homepage "https://github.com/mohittk/nanogate"
  url "https://github.com/mohittk/nanogate/archive/refs/tags/v0.1.5.tar.gz"
  sha256 "49760beda39094d10c6bda97c4f97642c3d6549b85b01e7349e97614c4a2eb48"
  license "MIT"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w -X main.version=#{version}"), "./cmd/nanogate"
  end

  test do
    assert_equal version.to_s, shell_output("#{bin}/nanogate version").strip
  end
end
