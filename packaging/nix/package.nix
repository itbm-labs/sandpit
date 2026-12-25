# The Nix package of Sandpit for Linux: the programs, gVisor, the systemd user
# unit, the man pages and the shell completions. The microVM backend is not in
# it, because its libkrun and its guest kernel are a separate build
# (packaging/guest).
{
  lib,
  buildGoModule,
  coreutils,
  fetchurl,
  installShellFiles,
  stdenv,
  zstd,
  src,
  # Give the version when you build the tag of a release.
  version ? null,
  commit ? "",
}:

let
  # value returns the text after prefix in the first line of the file that
  # starts with it. So the pins stay in one place.
  value =
    prefix: file:
    let
      line = lib.findFirst (lib.hasPrefix prefix) (throw "${toString file} has no line ${prefix}") (
        lib.splitString "\n" (builtins.readFile file)
      );
    in
    lib.removeSuffix "\"" (lib.removePrefix "\"" (lib.removePrefix prefix line));

  fetchRunsc = ../../scripts/fetch-runsc.sh;
  arch = stdenv.hostPlatform.go.GOARCH;
  gvisor = fetchurl {
    name = "gvisor-${arch}.tar.zstd";
    url =
      "https://storage.googleapis.com/gvisor/releases/release/"
      + "${value "PINNED_RELEASE=" fetchRunsc}/${stdenv.hostPlatform.uname.processor}/gvisor.tar.zstd";
    sha512 = value "PIN_ZSTD_${lib.toUpper arch}=" fetchRunsc;
  };
  unused = lib.splitString " " (value "UNUSED=" fetchRunsc);
  module = "github.com/itbm-labs/sandpit";
in
buildGoModule (finalAttrs: {
  pname = "sandpit";
  version =
    if version != null then version else value "	Version = " ../../internal/version/version.go;
  inherit src;

  vendorHash = "sha256-gzktSfo1HfuNYU0t4zsmoGXMsbBc9HBAWvWkKwew1vQ=";

  # Sandpit looks for its files in the folder of the packages.
  postPatch = ''
    substituteInPlace internal/backend/gvisor/runscpath/runscpath.go internal/backend/microvm/driver.go \
      --replace-fail '"/usr/lib/sandpit"' "\"$out/lib/sandpit\""
    substituteInPlace packaging/systemd/sandpitd.service \
      --replace-fail /usr/bin/sandpitd "$out/bin/sandpitd" \
      --replace-fail /bin/kill ${coreutils}/bin/kill
  '';

  # Only sandpit-vmm uses cgo. postBuild builds it.
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X ${module}/internal/version.Version=${finalAttrs.version}"
    "-X ${module}/internal/version.Commit=${commit}"
  ];
  subPackages = [
    "cmd/sandpit"
    "cmd/sandpitd"
    "cmd/sandpit-init"
    "cmd/sandpit-credential-1password"
    "cmd/sandpit-credential-aws"
    "cmd/sandpit-credential-azure"
    "cmd/sandpit-credential-gcp"
    "cmd/sandpit-credential-vault"
  ];
  nativeBuildInputs = [
    installShellFiles
    zstd
  ];
  postBuild = ''
    CGO_ENABLED=1 go build -trimpath -ldflags "${lib.concatStringsSep " " finalAttrs.ldflags}" -o sandpit-vmm ./cmd/sandpit-vmm
    go run ./packaging/man -version ${finalAttrs.version} man
  '';
  # The workflows of the repository run the tests.
  doCheck = false;

  postInstall = ''
    mkdir -p $out/lib/sandpit
    mv $out/bin/sandpit-init sandpit-vmm $out/lib/sandpit/
    ln -s sandpit $out/bin/git-remote-sandpit
    tar -xf ${gvisor} --zstd -C $out/lib/sandpit runsc gvisor-bin
    ${lib.concatMapStringsSep "\n" (f: "rm $out/lib/sandpit/gvisor-bin/${f}") unused}
    install -Dm644 packaging/systemd/sandpitd.service -t $out/lib/systemd/user
    install -Dm644 LICENSE NOTICE -t $out/share/doc/sandpit
    installManPage man/man*/*
    for shell in bash zsh fish; do
      $out/bin/sandpit completion $shell >sandpit.$shell
    done
    installShellCompletion sandpit.{bash,zsh,fish}
  '';
  # The programs of gVisor stay as gVisor tested them.
  dontStrip = true;
  dontPatchELF = true;

  meta = {
    description = "Sandboxes for coding agents";
    homepage = "https://${module}";
    license = lib.licenses.asl20;
    mainProgram = "sandpit";
    platforms = [
      "x86_64-linux"
      "aarch64-linux"
    ];
  };
})
