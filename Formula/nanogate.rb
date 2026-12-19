class Nanogate < Formula
  desc "Local-first LLM proxy with budget, privacy, and loop protections"
  homepage "https://github.com/mohittk/nanogate"
  url "https://github.com/mohittk/nanogate/archive/refs/tags/v0.1.1.tar.gz"
  sha256 "1c3612a7a29c1d01fdeda8e2791b9cc8afab464ef5402ce45e6aae015253ffd1"
  license "MIT"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w -X main.version=#{version}"), "./cmd/nanogate"
  end

  test do
    assert_equal version.to_s, shell_output("#{bin}/nanogate version").strip
  end
end
