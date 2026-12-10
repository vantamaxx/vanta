class Vanta < Formula
  desc "Python-simple, Rust-safe, C/LLVM-fast programming language toolchain"
  homepage "https://github.com/vantamaxx/vanta"
  url "https://github.com/vantamaxx/vanta/archive/refs/tags/v1.1.0.tar.gz"
  sha256 "0f50ad1968cffb4e1985cd4aae43285f9f22d0751c54dd36cfe3d333d3bdf054"
  license "Apache-2.0"
  head "https://github.com/vantamaxx/vanta.git", branch: "main"

  depends_on "go" => :build

  def install
    ldflags = %W[
      -s -w
      -X main.vantaVersion=#{version}
      -X main.vantaCommit=homebrew
      -X main.vantaBuildDate=#{time.iso8601}
    ]
    system "go", "build", *std_go_args(ldflags:), "."
    man1.install "docs/vanta.1"
    generate_completions_from_executable(bin/"vanta", "completion")
  end

  test do
    assert_match "vanta #{version}", shell_output("#{bin}/vanta --version")
    assert_equal "42\n", shell_output("#{bin}/vanta -e 'print(21 * 2)'")

    (testpath/"hello.vanta").write <<~VANTA
      fn inc(p: &mut int) { *p += 1 }
      let mut n = 41
      inc(&mut n)
      print(n)
    VANTA

    system bin/"vanta", "check", testpath/"hello.vanta"
    assert_equal "42\n", shell_output("#{bin}/vanta run #{testpath}/hello.vanta")
  end
end
