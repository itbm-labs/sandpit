# The Homebrew formula of Sandpit. scripts/homebrew-formula.sh makes it from
# the template packaging/homebrew/sandpit.rb of the Sandpit repository and
# from the checksums.txt of a release. Change the template, not the result.
#
# "brew audit" says that the version is redundant. Keep it: Homebrew finds
# the version in a URL of GitHub, but not in the URL of a mirror.
class Sandpit < Formula
  desc "Sandboxes for coding agents"
  homepage "https://github.com/itbm-labs/sandpit"
  version "{{VERSION}}"
  license "Apache-2.0"

  on_macos do
    # The vz backend needs macOS 13.
    depends_on macos: :ventura

    on_arm do
      url "{{DARWIN_ARM64_URL}}"
      sha256 "{{DARWIN_ARM64_SHA256}}"
    end
    on_intel do
      url "{{DARWIN_AMD64_URL}}"
      sha256 "{{DARWIN_AMD64_SHA256}}"
    end
  end

  on_linux do
    on_arm do
      url "{{LINUX_ARM64_URL}}"
      sha256 "{{LINUX_ARM64_SHA256}}"
    end
    on_intel do
      url "{{LINUX_AMD64_URL}}"
      sha256 "{{LINUX_AMD64_SHA256}}"
    end
  end

  # On macOS, the clean-up of Homebrew removes the execute bit of each file
  # that is not a macOS program. sandpit-init and mke2fs are Linux programs,
  # and the daemon refuses them without the execute bit.
  skip_clean "lib/sandpit"

  def install
    # The daemon finds sandpit-vmm and the credential helpers in its own
    # folder, and the guest files in ../lib/sandpit from that folder.
    bin.install "sandpit", "sandpitd", "sandpit-vmm", *Dir["sandpit-credential-*"]
    # Git runs git-remote-sandpit for the remotes of clone mode.
    bin.install_symlink "sandpit" => "git-remote-sandpit"
    lib.install "lib/sandpit"

    if OS.mac?
      # The guest agent is a Linux program, so it stays out of PATH.
      (lib/"sandpit").install "sandpit-init"
    else
      # The gVisor backend looks for the guest agent next to the daemon.
      bin.install "sandpit-init"
      inreplace "packaging/systemd/sandpitd.service", "/usr/bin/sandpitd", opt_bin/"sandpitd"
      (pkgshare/"systemd").install "packaging/systemd/sandpitd.service"
      (pkgshare/"apparmor").install "packaging/apparmor/sandpit"
    end

    man1.install Dir["share/man/man1/*"]
    man8.install Dir["share/man/man8/*"]
    generate_completions_from_executable(bin/"sandpit", "completion")
  end

  # There is no service block. The unit that Homebrew writes for systemd
  # stops all sandboxes with the daemon, and its launchd agent is not the
  # agent that Sandpit manages.
  def caveats
    s = <<~EOS
      Start the daemon as your own user, not as root:
        sandpit daemon start
      Then check the host:
        sandpit doctor

      After an upgrade, start the new daemon. The sandboxes keep running:
        sandpit daemon stop
        sandpit daemon start

      Do not use "brew services" for the daemon.
    EOS
    on_linux do
      s += <<~EOS

        The systemd user unit and the AppArmor profile are in:
          #{opt_pkgshare}
        The gVisor backend also needs runsc. See:
          https://github.com/itbm-labs/sandpit/blob/main/docs/install.md
      EOS
    end
    s
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/sandpit --version")
    assert_match version.to_s, shell_output("#{bin}/sandpitd --version")
    assert_equal (bin/"sandpit").realpath, (bin/"git-remote-sandpit").realpath

    arch = Hardware::CPU.arm? ? "arm64" : "amd64"
    assert_predicate lib/"sandpit/guest/#{arch}/mke2fs", :executable?
    if OS.mac?
      kernel = Hardware::CPU.arm? ? "Image" : "bzImage"
      assert_path_exists lib/"sandpit/#{kernel}"
      assert_predicate lib/"sandpit/sandpit-init", :executable?
      # The helper can start a virtual machine only with this entitlement.
      assert_match "com.apple.security.virtualization",
                   shell_output("codesign -d --entitlements - #{bin}/sandpit-vmm 2>/dev/null")
    else
      assert_path_exists lib/"sandpit/libkrun.so.1"
      assert_predicate bin/"sandpit-init", :executable?
    end
  end
end
