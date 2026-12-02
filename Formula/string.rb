# The release workflow writes this file with tools/release for each release
# and commits it to main, so a change to it belongs in tools/release.
class String < Formula
  desc "Command-line access to String Web Access"
  homepage "https://github.com/usestring/cli"
  version "0.3.2"
  license "MIT"

  livecheck do
    url :stable
    regex(/^v?(\d+(?:\.\d+)+)$/i)
  end

  on_macos do
    on_arm do
      url "https://github.com/usestring/cli/releases/download/v0.3.2/string_darwin_arm64.tar.gz"
      sha256 "62102c5992615a0d39dbea74e1226614b05138ec9d7d1c8f7a86de14ff23185f"
    end
    on_intel do
      url "https://github.com/usestring/cli/releases/download/v0.3.2/string_darwin_amd64.tar.gz"
      sha256 "50a576ff46512f2369d6901f91c818042abc6adbd63a00201d86b31aa2857f5a"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/usestring/cli/releases/download/v0.3.2/string_linux_arm64.tar.gz"
      sha256 "bd0926338bf4399b87597d6a517a1a55cf5dade34efc9a28d5d75814d273b8be"
    end
    on_intel do
      url "https://github.com/usestring/cli/releases/download/v0.3.2/string_linux_amd64.tar.gz"
      sha256 "5a7f471aebde4d9c64c0b9d014fc92e666b1bd6ffa11e501e67e146372d368b8"
    end
  end

  def install
    bin.install "string"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/string --version")

    # Without a key, fetch and search go out over the network; a key-only command is refused
    # before any request, so it checks the missing-key path offline.
    ENV.delete("STRING_API_KEY")
    ENV.delete("XDG_CONFIG_HOME")
    assert_match "needs a key", shell_output("#{bin}/string sitemap list 2>&1", 3)
  end
end
