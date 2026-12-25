# Organisation policy

This page is for administrators of managed computers. An organisation
policy is a signed policy bundle that you put in a system folder. The
daemon of each user reads it. Local rules and settings cannot widen it.
The page tells how to make a signing key, how to write, sign and deploy
a bundle, what users see, and how to find problems.

## What the organisation policy does

- It adds locked network rules. A user cannot change or remove them.
- It can allow only the hosts that you give (closed mode).
- It can set the preset of each sandbox, or the widest preset that a user
  can choose.
- It can turn approvals off, so that the gateway never asks the user.
- It can add decision hooks that run before the rules of the user.
- It can limit the backends, the workspace modes, the SSH agent, the
  browser shim, Docker, driver plug-ins, credential helpers, kits and the
  registry credentials of the mirror.
- It can add [event sinks](event-sinks.md#organisation-sinks).
- When the bundle is not valid or expired, Sandpit fails closed. It
  refuses new sandboxes and denies all network traffic.

With no bundle, Sandpit works as usual. The organisation policy holds no
secret.

## The bundle

### Folder

The bundle is in one folder for each computer:

| System | Folder |
| --- | --- |
| Linux and other Unix systems | `/etc/sandpit/org-policy` |
| macOS | `/Library/Application Support/Sandpit/org-policy` |
| Windows | `%ProgramData%\Sandpit\org-policy` |

No setting and no environment variable changes this folder in a release
build.

### Parts

| Part | Contents | Limit |
| --- | --- | --- |
| `org-policy.yaml` | The policy document. | 1 MiB |
| `org-policy.yaml.minisig` | The minisign signature of the document. | 4 KiB |
| `keys/*.pub` | The minisign public keys that the daemon trusts. | 16 keys of 4 KiB |

The daemon ignores other files in the folder.

### Owner and permissions

Only an administrator can change the bundle. The daemon checks this each
time that it reads the bundle. A bundle that fails the check is not
valid.

On Linux and macOS:

- The folder, the `keys` folder and each file belong to root.
- The group and other users cannot write to them.
- Each parent folder belongs to root, and the group and other users
  cannot write to it. A parent folder with the sticky bit, such as
  `/tmp`, is permitted.
- A file of the bundle is a regular file, not a symbolic link.
- The daemon runs as the user, so the user must be able to read the
  files. Use mode 0755 for the folders and 0644 for the files.

On Windows:

- The owner of the folder and of each file is SYSTEM, Administrators or
  TrustedInstaller.
- Only SYSTEM and Administrators can write to them.
- A link or a junction in the path is an error.

This command gives the folder the correct access control list:

```bat
icacls "%ProgramData%\Sandpit\org-policy" /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" "*S-1-5-32-545:(OI)(CI)RX"
```

A file that an administrator account makes can belong to that account,
not to Administrators. This command makes Administrators the owner of the
folder and of each file:

```bat
icacls "%ProgramData%\Sandpit\org-policy" /setowner *S-1-5-32-544 /T
```

### States

| State | Meaning | What Sandpit does |
| --- | --- | --- |
| `none` | The folder is missing, or it has no part of a bundle. | Sandpit works with no organisation policy. |
| `active` | The bundle is valid. | Sandpit applies the policy. |
| `invalid` | A part is there, but the bundle is not valid. | Sandpit [fails closed](#fail-closed). |
| `expired` | The bundle is valid, but it expired. | Sandpit [fails closed](#fail-closed). |

A bundle is not valid when, for example, a part is missing, the signature
is bad, the document has an unknown key, the owner check fails or the
serial is lower than the serial of the last valid bundle.

## Make a signing key

Make the key on a computer that you trust. Keep the secret key on that
computer, for example on a computer with no network.

1. Make a key pair:

   ```sh
   sandpit policy org keygen --public-key acme-2027.pub --secret-key acme-2027.key
   ```

2. Type a password two times. Sandpit does not show the password.

3. Write down the key ID that keygen prints.

- Keygen writes the public key with mode 0644 and the secret key with
  mode 0600. On Windows, only you and the system can open the secret
  key file.
- Keygen never writes over a file. It never prints the secret key or
  the password.
- The encryption of the secret key needs about 1 GiB of memory for some
  seconds.
- `--password-file FILE` reads the password from a file of one line, or
  from a pipe. Use it in a script.
- `--no-password` writes a secret key that is not encrypted. Do not use
  it for a real key.
- The minisign tool can use the same key files, and it can make them.

### Change the signing key

The `keys` folder can hold up to 16 public keys. The daemon accepts a
signature of each of them. To change the key with no gap:

1. Make a new key pair.
2. Deploy a bundle that has the old and the new public key in `keys`.
   Sign it with the old key.
3. Sign the next bundle with the new key.
4. Remove the old public key in a later bundle.

To stop trusting a key at once, remove its public key from `keys` in the
next bundle, and sign that bundle with another key.

## Write the policy document

This example allows only the model API and the npm registry, and limits
the sandboxes:

```yaml
apiVersion: sandpit.dev/v1
kind: OrgPolicy
metadata:
  name: acme-eng
  serial: 7
  issued: 2026-12-01T00:00:00Z
  expires: 2027-03-01T00:00:00Z
network:
  mode: closed
  max_preset: balanced
  approvals: off
  rules:
    - allow: network
      hosts: ["api.anthropic.com", "registry.npmjs.org"]
    - deny: network
      id: no-paste
      hosts: ["**.pastebin.com"]
    - allow: http
      hosts: ["api.github.com"]
      methods: [GET]
sandboxes:
  ssh_agent: off
  plugins: off
secrets:
  helpers: [vault]
  import_env: off
kits:
  allowed: ["ghcr.io/acme/kits/**"]
```

An unknown key is an error. A switch is `allowed` or `off`; `on` is the
same as `allowed`. A switch that you do not give is `allowed`.

### metadata

| Key | Value |
| --- | --- |
| `name` | The name of the policy: 1 to 64 lower case letters, digits, `.`, `_` and `-`. |
| `serial` | A number from 1. Give each new bundle a higher serial. |
| `issued` | The time from which the bundle is valid, in RFC 3339 form. |
| `expires` | The time at which the bundle expires, at most 400 days after `issued`. |

The clock of a computer can be wrong by up to 5 minutes in each
direction.

### network

| Key | Value |
| --- | --- |
| `mode` | `closed` (the default) or `open`. See [Closed and open mode](#closed-and-open-mode). |
| `preset` | `allow-all`, `balanced` or `deny-all`. Each sandbox uses this preset. |
| `max_preset` | The widest preset that a user can choose. |
| `approvals` | `allowed` (the default) or `off`. With `off`, a request that would ask the user is denied. |
| `rules` | Locked rules, at most 1024. |
| `decision_hooks` | Decision hooks of the organisation, at most 8. |

`preset` cannot allow more than `max_preset`.

A rule has the syntax of the [policy file](network-policy.md#the-policy-file),
with these differences:

- A rule has no `sandbox` key. It applies to all sandboxes.
- `id` gives the rule an ID of up to 60 letters, digits, `-`, `_` and
  `.`. Sandpit adds `org-` before it. A rule with no `id` gets the ID
  `o-` and 8 hex digits.
- `methods` and `paths` are only for `http` rules.

A decision hook has the keys of the setting `decision_hooks`:

- `exec` is the absolute path of a program. Put the program in a folder
  that only an administrator can change. The program runs as the user.
- `url` starts with `https://`. `http://` is permitted only for a
  loopback address, such as `127.0.0.1`.
- `timeout` is at most 1 minute. The default is 2 seconds.

### sandboxes

| Key | Value |
| --- | --- |
| `backends` | The backends that a sandbox can use: `gvisor`, `libkrun`, `vz`, `openvmm`, `microvm` or the name of a driver plug-in. Empty: all. |
| `workspace_modes` | The workspace modes that a sandbox can use: `direct`, `mountless`, `clone`, `review`. Empty: all. |
| `ssh_agent` | SSH agent forwarding. |
| `browser_shim` | The browser shim that sends URLs to the host. |
| `docker` | The Docker Engine in a sandbox. |
| `display` | The virtual screen of a sandbox (`--display`). See [The display of a sandbox](display.md). |
| `plugins` | Driver plug-ins. |

### secrets

| Key | Value |
| --- | --- |
| `helpers` | The credential helpers that a secret can use. Empty: all. |
| `import_env` | `sandpit secret import-env` and `sandpit secret import`. |

### kits

| Key | Value |
| --- | --- |
| `allowed` | Kit reference patterns. `true`, empty or not there: all kits. `false`: no kit. |
| `denied_capabilities` | Kit capabilities that no kit can use, for example `docker-auth@1`. |

A pattern matches the whole kit reference. `*` matches the text in one
part between `/` characters. A part `**` matches any number of parts. A
pattern with no tag and no digest also matches the reference with a tag
or a digest. A capability with no namespace is in
`com.docker.sandbox`. A capability with no version matches each version.

`allowed` also limits the sources of kits. A kit that a user builds from a
folder or a Git repository has the reference `sandpit.invalid/kit/NAME`, or
the reference of `kit build -t`. An OCI layout has a reference that starts
with `oci-layout:`. When the list has only patterns of your registry, users
can still give such a name to a kit that they built. To prevent that, also
use [signatures](#signatures).

### signatures

The images of kits and templates that need a signature. The key has the
format of the setting `signatures`:

```yaml
signatures:
  - images: ["ghcr.io/acme/**"]
    keys: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFUHglVyondunw9muuPx5iK6kAly94X72cNq2+pWEfSk"]
```

| Key | Value |
| --- | --- |
| `images` | Patterns of image references, as in `kits.allowed`. |
| `keys` | PEM or SSH public keys. A signature of one of them is enough. |

An image must obey the rules of the organisation and the rules of the user.
See [Signatures](configuration.md#signatures).

### mirror and event_sinks

| Key | Value |
| --- | --- |
| `mirror.host_credentials` | The registry mirror can use the registry credentials of the host. |
| `event_sinks` | Event sinks of the organisation. See [Organisation sinks](event-sinks.md#organisation-sinks). |

## Sign and check the bundle

1. Sign the document:

   ```sh
   sandpit policy org sign org-policy.yaml --secret-key acme-2027.key
   ```

   Sign checks the document first. It writes `org-policy.yaml.minisig`.
   It never prints the key or the password.

2. Put the bundle in a staging folder:

   ```text
   staging/
     org-policy.yaml
     org-policy.yaml.minisig
     keys/acme-2027.pub
   ```

3. Check the bundle:

   ```sh
   sandpit policy org verify staging --no-owner-check
   ```

   The exit code is 0, and the output starts with "The bundle is valid."

`--no-owner-check` skips the owner check, because the staging folder
belongs to you. Verify does not compare the serial with an earlier
bundle.

The minisign tool can also sign the document. The trusted comment must
start with `sandpit-org-policy`:

```sh
minisign -S -s acme-2027.key -m org-policy.yaml -t "sandpit-org-policy"
```

## Deploy the bundle

Follow these rules on each system:

- Copy each file to a temporary name in the same folder. Then rename it
  into place.
- Replace the document first and the signature last. Until the
  signature is in place, the bundle is not valid, and the daemon waits 2
  seconds and reads it again.
- Do not remove the folder to change the bundle. With no folder, there
  is no organisation policy.
- Give each new bundle a higher serial.

### Linux

1. Make the folders:

   ```sh
   sudo install -d -o root -g root -m 0755 /etc/sandpit/org-policy/keys
   ```

2. Copy the public keys:

   ```sh
   sudo install -o root -g root -m 0644 ~/staging/keys/*.pub /etc/sandpit/org-policy/keys/
   ```

3. Copy the document, then the signature:

   ```sh
   cd /etc/sandpit/org-policy
   sudo install -o root -g root -m 0644 ~/staging/org-policy.yaml org-policy.yaml.new
   sudo mv org-policy.yaml.new org-policy.yaml
   sudo install -o root -g root -m 0644 ~/staging/org-policy.yaml.minisig org-policy.yaml.minisig.new
   sudo mv org-policy.yaml.minisig.new org-policy.yaml.minisig
   ```

4. Check the deployed bundle:

   ```sh
   sandpit policy org verify
   ```

Configuration management tools such as Ansible or Puppet can do the same
steps.

### macOS

Use your device management (MDM) system. Deploy a package or a script
that runs as root. It puts the bundle in
`/Library/Application Support/Sandpit/org-policy` with owner `root`, mode
0755 for the folders and 0644 for the files. Use the same order as on
Linux: keys, document, then signature.

### Windows

Use Group Policy, Intune or another device management system. Copy the
files to `%ProgramData%\Sandpit\org-policy` as SYSTEM or as an
administrator. Then set the owner and the access control list with the
`icacls` commands in [Owner and permissions](#owner-and-permissions). Use
the same order as on Linux: keys, document, then signature.

## How the daemon reads the bundle

The daemon reads the bundle:

- when it starts,
- when a file in the folder changes,
- every 30 seconds, because file events can miss a change of a device
  management system,
- when a user runs `sandpit daemon reload`, or on the signal `SIGHUP`,
- when a user runs `sandpit policy org reload`. This needs the `admin`
  scope.

When a new bundle is not valid, the daemon reads it again after 2
seconds, because a deploy can be half done.

The daemon keeps the serial of the last valid bundle in
`org-policy.json` in its state folder. It refuses a bundle with a lower
serial. A bundle with the same serial is valid. A user can remove the
state file, so the expiry date is the real limit of a bundle.

## Expiry

- A bundle expires at most 400 days after it is issued.
- 7 days before the expiry, `sandpit policy org show` and
  `sandpit policy org verify` show a warning. The daemon sends an
  `org-policy` alert once a day.
- When the bundle expires, Sandpit fails closed.

Deploy a new bundle with a higher serial before the old bundle expires.

The daemon sends an `org.policy` event each time that the state
changes, and an `org-policy` alert when it fails closed. Use an
[organisation sink](event-sinks.md#organisation-sinks) to collect them.

## What users see

`sandpit policy org show` shows the state, the limits and the locked
rules:

```console
$ sandpit policy org show
State:                          active
Folder:                         /etc/sandpit/org-policy
Name:                           acme-eng
Serial:                         7
Issued:                         2026-12-01T00:00:00Z
Expires:                        2027-03-01T00:00:00Z
Key ID:                         3B5A0E2C9F1D7A44
Mode:                           closed (a host needs an allow rule of the organisation policy)
Preset:                         up to balanced
Approvals:                      off (the organisation policy turns it off)
Decision hooks:                 0
Backends:                       all
Workspace modes:                all
SSH agent:                      off (the organisation policy turns it off)
Browser shim:                   allowed
Docker:                         allowed
Driver plug-ins:                off (the organisation policy turns it off)
Mirror host credentials:        allowed
Credential helpers:             vault
Secrets from the environment:   off (the organisation policy turns it off)
Kits:                           ghcr.io/acme/kits/**

Locked rules (3):
ID             DECISION   KIND      HOSTS                                  METHODS   PATHS
o-1f2e3d4c     allow      network   api.anthropic.com,registry.npmjs.org
org-no-paste   deny       network   **.pastebin.com
o-9a8b7c6d     allow      http      api.github.com                         GET
```

- `sandpit policy ls` starts with one line about the organisation
  policy. The source of each locked rule is `org (locked)`.
- `sandpit policy check` tells when the organisation policy makes the
  decision: "Source: the organisation policy (only an administrator can
  change it)".
- A change that the policy does not allow fails with exit code 125 and
  the hint "Ask your administrator. Run: sandpit policy org show". The
  API answers 403 with the reason `org_locked`. Examples: remove a
  locked rule, allow a host that an organisation rule denies, choose a
  wider preset.
- `sandpit policy reset` uses the preset of the organisation policy, or
  `max_preset` when it is narrower than `balanced`.

## Network rules of the organisation

### Order

The organisation layer comes before all local rules:

1. A bundle that is not valid or expired denies all traffic.
2. An organisation deny rule that matches denies.
3. For a destination that no organisation allow rule matches, the
   decision hooks of the organisation run. A deny denies. An allow lets
   the destination pass the closed mode.
4. In the closed mode, a destination that no organisation allow rule or
   hook allows is denied.
5. The organisation `http` allow rules narrow each HTTP request to their
   methods and paths.
6. The [local rules](network-policy.md#order-of-the-rules) decide next.
   An organisation allow rule also counts as an allow rule there. A
   local deny rule can still deny.

### Closed and open mode

- `closed`: a sandbox can reach only the hosts that an organisation
  allow rule or hook allows. A local rule can narrow this, but not widen
  it. A new local allow rule for a host outside the organisation rules
  fails with `org_locked`.
- `open`: the local rules and the preset apply as usual. The
  organisation deny rules, hooks and HTTP rules apply first.

In both modes, a local allow rule for a host that an organisation deny
rule covers fails with `org_locked`.

### Rule IDs

The policy log and `sandpit policy check` show the ID of the rule that
made a decision:

| Rule ID | Decision |
| --- | --- |
| `org-ID` | The organisation rule with `id: ID`. |
| `o-` and 8 hex digits | An organisation rule with no `id`. |
| `org:not-allowed` | The closed mode denies a destination that no organisation rule allows. |
| `org:http-not-allowed` | The organisation `http` rules do not allow this method or path. |
| `org:hook:NAME` | A decision hook of the organisation. NAME is the file name of the program, or the host of the URL. |
| `org:invalid` | The bundle is not valid or expired. |

### Decision hooks

A decision hook of the organisation gets the same JSON as a
[local decision hook](network-policy.md#decision-hooks), and it gives the
same answer. It runs before all local rules, for each destination that no
organisation rule matches. The reason that it gives is added to the
reason of the decision. A failure, a timeout or bad output means that the
hook does not decide. In the closed mode, the destination is then denied.

### Approvals

With `approvals: off`, the gateway never asks the user. A request that
would ask is denied at once. This also applies to approvals of URLs and
of SSH signatures.

A change that turns approvals on (`PUT /v1/policy`, for example from the
desktop app) then fails with `org_locked`. The daemon changes no
setting.

## Fail closed

When the bundle is not valid or expired:

- The gateway denies all network traffic of each sandbox with the rule
  `org:invalid`. This includes host services. The daemon also denies each
  new connection of a kit host port (`host-port@1`) with `org:invalid`.
- The daemon refuses to make or start a sandbox. The API answers 403 with
  the reason `org_policy_invalid`, and the CLI exits with code 125.
- Running sandboxes keep running, with no network. `sandpit exec` still
  works.
- Each check in
  [Limits on sandboxes, secrets and kits](#limits-on-sandboxes-secrets-and-kits)
  refuses all, for example each credential helper.
- `sandpit policy org show` shows the error, for example a bad signature
  or a lower serial.

To recover, deploy a valid bundle with a serial that is not lower than
the last valid serial. The daemon applies it within 30 seconds. Running
sandboxes get their network back at once.

## Limits on sandboxes, secrets and kits

| Limit | What the user sees |
| --- | --- |
| A backend or a workspace mode that is not allowed | `create` and `start` fail with `org_locked`. With `--backend auto`, Sandpit selects only an allowed backend. |
| `ssh_agent: off` | `--ssh-agent` fails with `org_locked`. A kit that needs `ssh-agent@1` fails with `kit_capability_unsupported`. |
| `browser_shim: off` | The next start of a sandbox has no browser shim. |
| `docker: off` | The next start of a sandbox has no Docker Engine. A kit with `dockerd@1` fails. |
| `display: off` | `--display` fails with `org_locked`. The start of a sandbox with a display, a move of it to this host and each new viewer connection also fail with `org_locked`. |
| `plugins: off` | The daemon does not start driver plug-ins. After you allow them again, restart the daemon. A sandbox on a plug-in backend fails with `org_locked`. |
| `helpers` | `sandpit secret set --helper H` fails when H is not in the list. |
| `import_env: off` | `sandpit secret import-env` and `sandpit secret import` fail, and `sandpit setup` skips the import. The CLI checks this, because the daemon cannot tell where a secret value comes from. |
| `kits.allowed`, `kits.denied_capabilities` | A kit or a capability that is not allowed fails with `org_locked`. When the policy denies `host-port@1`, a running sandbox cannot open new connections of its kit host ports. |
| `mirror.host_credentials: off` | The registry mirror does not use the registry credentials of the host. |

## Threat model

The organisation policy protects against:

- an agent in a sandbox that tries to reach a host that the organisation
  does not allow,
- a mistake of a user on a managed computer, for example an allow rule
  that is too wide.

It does not protect against a user who runs a changed Sandpit program, or
who has administrator rights on the computer. Use it with your other
controls, for example a network firewall.

- The signature prevents a change of the document. Only a holder of the
  secret key can make a valid bundle.
- The owner check prevents a user with no administrator rights from
  replacing the bundle.
- The serial prevents a return to an older bundle, while the state file
  is there. The expiry date limits the life of each bundle.
- A release build ignores `SANDPIT_ORG_POLICY_DIR`. Only a test build
  reads it.
- The bundle holds no secret. Each user can read it.

## Problems

| Problem | What to do |
| --- | --- |
| `State: invalid` and the error tells about the owner or the mode. | Set the owner and the mode as in [Owner and permissions](#owner-and-permissions). Check each parent folder too. |
| The error tells that the signature is not valid. | Sign the document again after each change. Make sure that the public key of the secret key is in `keys`. |
| The error tells that the trusted comment is wrong. | Sign with `sandpit policy org sign`, or give minisign `-t "sandpit-org-policy"`. |
| The error tells that the serial is lower than the serial of the last valid bundle. | Give the bundle a higher serial, sign it again and deploy it. |
| `State: expired`. | Deploy a new bundle with a later `expires` date. Check the clock of the computer. |
| The daemon does not see a new bundle. | Run `sandpit policy org reload`, or wait 30 seconds. |
| A user cannot add an allow rule. | The closed mode allows only the hosts of the organisation rules. Add the host to the organisation policy. |
| `sandpit policy org verify` exits with 1 in a staging folder. | Add `--no-owner-check`. |
