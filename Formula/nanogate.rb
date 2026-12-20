class Nanogate < Formula
  desc "Local-first LLM proxy with budget, privacy, and loop protections"
  homepage "https://github.com/mohittk/nanogate"
  url "https://github.com/mohittk/nanogate/archive/refs/tags/v0.1.4.tar.gz"
  sha256 "f8eb270bd9262c0980ef38fbabd9f88f028e05284ff240c2119167f028372f0b"
  license "MIT"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w -X main.version=#{version}"), "./cmd/nanogate"
  end

  test do
    assert_equal version.to_s, shell_output("#{bin}/nanogate version").strip
  end
end
