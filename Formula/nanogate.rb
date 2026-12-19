class Nanogate < Formula
  desc "Local-first LLM proxy with budget, privacy, and loop protections"
  homepage "https://github.com/mohittk/nanogate"
  url "https://github.com/mohittk/nanogate/archive/refs/tags/v0.1.0.tar.gz"
  sha256 "132f638bae9ba61000d4019cd7003be2545417029af93307cd92b16233580440"
  license "MIT"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w -X main.version=#{version}"), "./cmd/nanogate"
  end

  test do
    assert_equal version.to_s, shell_output("#{bin}/nanogate version").strip
  end
end
