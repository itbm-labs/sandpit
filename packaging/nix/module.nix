# The NixOS module of Sandpit:
#
#   services.sandpit = {
#     enable = true;
#     users = [ "alice" ];
#   };
#
# Each user of the list gets the daemon as a user service, and the subordinate
# IDs that the gVisor backend needs.
self:
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.sandpit;
in
{
  options.services.sandpit = {
    enable = lib.mkEnableOption "Sandpit, sandboxes for coding agents";
    package = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${pkgs.stdenv.hostPlatform.system}.sandpit;
      defaultText = lib.literalExpression "the package of the flake";
      description = "The Sandpit package.";
    };
    users = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      example = [ "alice" ];
      description = "The users that run Sandpit. systemd starts the daemon of a user at the log-in.";
    };
  };

  config = lib.mkIf cfg.enable {
    environment.systemPackages = [ cfg.package ];
    users.users = lib.genAttrs cfg.users (_: {
      autoSubUidGidRange = lib.mkDefault true;
    });

    # The unit of the package, with these changes.
    systemd.packages = [ cfg.package ];
    systemd.user.services.sandpitd = lib.mkIf (cfg.users != [ ]) {
      wantedBy = [ "default.target" ];
      # newuidmap and newgidmap are in /run/wrappers. The credential helpers run
      # tools from the profiles, and clone mode runs git.
      path = [
        "/run/wrappers"
        "%h/.nix-profile"
        "/etc/profiles/per-user/%u"
        "/run/current-system/sw"
        pkgs.git
      ];
      unitConfig.ConditionUser = map (user: "|${user}") cfg.users;
      # An upgrade does not stop the daemon. Run: sandpit daemon restart
      restartIfChanged = false;
    };
  };
}
