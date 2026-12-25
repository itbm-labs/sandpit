// Package orgpolicy reads and checks the organisation policy of Sandpit: a
// policy document that an administrator signs and puts in a system
// folder. Local rules and settings cannot widen it.
//
// # Folder
//
// The folder is paths.OrgPolicyDir():
//
//   - Linux and other Unix systems: /etc/sandpit/org-policy
//   - macOS: /Library/Application Support/Sandpit/org-policy
//   - Windows: %ProgramData%\Sandpit\org-policy
//
// It holds three parts:
//
//	org-policy.yaml          the policy document (at most 1 MiB)
//	org-policy.yaml.minisig  its minisign signature (at most 4 KiB)
//	keys/*.pub               the trusted minisign public keys (at most 16)
//
// Only an administrator can change the folder (CheckOwner). On Unix, the
// folders and the files belong to root, and the group and other users
// cannot write to them. The daemon user must be able to read them, so
// use mode 0755 for the folders and 0644 for the files. On Windows, they
// belong to SYSTEM, Administrators or TrustedInstaller, and no other
// account can write to them. A file of the bundle must be a regular file,
// not a link. On Windows, a link or a junction in the path is an error.
//
// To change a bundle, replace each file with a new file that you rename
// into place, and replace the signature last. A half-done change is not
// valid, so the daemon fails closed until the change is complete. Do not
// remove the folder to change it: with no folder, there is no
// organisation policy.
//
// # Signature
//
// The signature is a minisign Ed25519 signature: prehashed ("ED"), as the
// minisign tool makes by default, or the older form ("Ed"). Its trusted
// comment must start with "sandpit-org-policy", so that a signature of
// another file that the same key signs is not valid here. Sign and
// Keygen make such signatures and keys. The minisign tool can make them
// too:
//
//	minisign -S -s org.key -m org-policy.yaml -t "sandpit-org-policy"
//
// The package checks the size of each file first, then the signature over
// the exact bytes of the document, and only then parses the document.
//
// # Document
//
//	apiVersion: sandpit.dev/v1
//	kind: OrgPolicy
//	metadata:
//	  name: acme-eng
//	  serial: 7                       # never lower than the last bundle
//	  issued: 2026-12-01T00:00:00Z
//	  expires: 2027-03-01T00:00:00Z   # at most 400 days after issued
//	network:
//	  mode: closed                    # closed (default) | open
//	  preset: ""                      # a preset that each sandbox must use
//	  max_preset: balanced            # the widest preset of the user
//	  approvals: allowed              # allowed (default) | off
//	  rules:                          # the syntax of the policy file
//	    - allow: network
//	      hosts: ["api.anthropic.com", "*.npmjs.org"]
//	    - deny: network
//	      hosts: ["*.pastebin.com"]
//	    - allow: http
//	      hosts: ["api.github.com"]
//	      methods: [GET]
//	  decision_hooks:
//	    - url: https://opa.acme.example/v1/sandpit
//	sandboxes:
//	  backends: [libkrun, vz, openvmm] # empty: all
//	  workspace_modes: []              # direct, mountless, clone, review
//	  ssh_agent: off
//	  browser_shim: allowed
//	  docker: allowed
//	  plugins: off
//	  display: allowed
//	secrets:
//	  helpers: [vault, 1password]      # empty: all
//	  import_env: allowed
//	kits:
//	  allowed: ["ghcr.io/acme/kits/**"] # true or empty: all; false: none
//	  denied_capabilities: [docker-auth@1]
//	signatures:                        # kits and templates that need a signature
//	  - images: ["ghcr.io/acme/**"]
//	    keys: ["ssh-ed25519 AAAA..."]  # SSH or PEM public keys: one is enough
//	mirror:
//	  host_credentials: allowed
//	event_sinks:                       # the format of the settings
//	  - name: acme-siem
//	    type: syslog
//	    network: tls
//	    address: siem.acme.example:6514
//	    format: ocsf
//
// An unknown key is an error. A switch is allowed or off ("on" is the same
// as allowed). The rules are locked: the user cannot remove them, and they
// have no sandbox scope. The policy engine checks each host pattern again
// when the daemon installs the policy.
//
// # States
//
//   - StateNone: the folder is missing, or it has no part of a bundle.
//     Sandpit works with no organisation policy.
//   - StateInvalid: a part is there, but the bundle is not valid (for
//     example a bad signature, an unknown key, a parse error, a failed
//     owner check, a missing part or a lower serial). The daemon fails
//     closed: it denies all network traffic and refuses new sandboxes.
//   - StateExpired: the bundle is valid but expired. The daemon fails
//     closed.
//   - StateActive: the bundle is valid. Status.ExpiresSoon tells when it
//     expires in less than 7 days.
//
// The clock can be wrong by up to ClockSkew (5 minutes) in each direction.
//
// # Watcher
//
// The Watcher checks the folder when a file changes, every 30 seconds
// (file events can miss a change that device management makes) and when
// Reload is called, for SIGHUP and the API. When a new bundle is not
// valid, it checks it again after 2 seconds, because a deploy can be half
// done. It does the same when the parts of the bundle go away, so that a
// deploy that removes the old parts first does not drop the policy. It
// keeps the serial of the last valid bundle in the state file
// (paths.Paths.OrgPolicyStateFile), and refuses a bundle with a lower
// serial. The user can change that file, so the expiry date is the real
// limit of a bundle.
//
// # Threat model
//
// The organisation policy protects against an agent in a sandbox and
// against a mistake of the user on a managed computer. It does not
// protect against a user who runs a changed Sandpit program. A bundle
// holds no secret. The package does not import the policy engine: the
// daemon converts a Document into the organisation layer of the engine.
package orgpolicy
