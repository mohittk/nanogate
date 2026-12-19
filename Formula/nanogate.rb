class Nanogate < Formula
  desc "Local-first LLM proxy with budget, privacy, and loop protections"
  homepage "https://github.com/mohittk/nanogate"
  url "https://github.com/mohittk/nanogate/archive/refs/tags/v0.1.2.tar.gz"
  sha256 "4a9ae6b722583f21d79ac3a4a87e96062ef9cf9bc7097101bb975edb08e73f6b"
  license "MIT"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w -X main.version=#{version}"), "./cmd/nanogate"
  end

  test do
    assert_equal version.to_s, shell_output("#{bin}/nanogate version").strip
  end
end
