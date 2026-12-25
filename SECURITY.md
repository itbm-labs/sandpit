# Security policy

This page tells you how to report a vulnerability in Sandpit, which versions
get security fixes, and what Sandpit protects. The full threat model is in
[docs/security.md](docs/security.md).

## Report a vulnerability

Do not report a vulnerability in a public issue, a pull request or a
discussion.

1. Go to the [Security tab](https://github.com/itbm-labs/sandpit/security) of the
   repository.
2. Select **Report a vulnerability**. This opens a private report that only
   the maintainers can see.
3. Tell us:
   - the version (`sandpit version`) and the host (`sandpit doctor`),
   - the steps to reproduce the problem,
   - what an attacker can do with it.
4. Do not put real secrets, API keys or tokens in the report.

We try to answer in 5 working days. We tell you our plan and the date of the fix.
We publish a GitHub security advisory and give you credit, unless you ask us
not to.

Examples of security problems:

- Code in a sandbox reads or changes host files outside the workspace and
  the mounts that you gave.
- Code in a sandbox gets a real secret value, or uses a secret with a host
  outside its binding.
- Traffic from a sandbox goes out without a policy decision, or reaches a
  host that the policy denies.
- Code in a sandbox reaches the daemon API, the host loopback interface, a
  private network or a cloud metadata address without a rule.
- A sandbox reaches another sandbox.
- A log, an event or an audit record contains a secret value.

## Supported versions

Sandpit is in phase 1, before version 1.0. Only the latest release gets
security fixes. Update to the latest release before you report a problem.

| Version | Security fixes |
| --- | --- |
| Latest 0.x release | Yes |
| Older releases | No |

## Threat model in short

Sandpit treats the agent, and all code that it runs, as hostile. It
protects host files, host credentials, the host network and the other
sandboxes.

| Threat | Phase 1 control |
| --- | --- |
| Escape from the guest to the host | gVisor user-space kernel and a jailed helper process for each sandbox. gVisor is a weaker boundary than a virtual machine. |
| Read of host files | Only the workspace and the mounts that you give are visible. |
| Code that runs on the host later | The daemon restores Git hooks that the agent adds or changes, and sends an alert for dangerous `.git/config` keys. |
| Theft of credentials | The guest sees only placeholders. The proxy adds the real value on the host, only for the bound hosts. |
| Data exfiltration | Network egress is denied by default, DNS is filtered, and each connection has an audit record. |
| Access to the host network | Loopback, private, link-local and metadata ranges are blocked. Host ports need a rule. |
| Use of the daemon API from a guest | The API socket is never in a guest. The daemon checks the peer credentials of each connection. |

Some risks stay. For example, the agent can read all files in the
workspace, and data can leave through a host that the policy allows. See
[docs/security.md](docs/security.md) for the full table and the limits of
phase 1.

## Signed releases

Each release has a `checksums.txt` file with a keyless cosign (Sigstore)
signature, and an SBOM for each archive and package. The base templates on
`ghcr.io/itbm-labs/sandpit` have a cosign signature, and each release pins them
by digest. The agent templates are not published: Sandpit builds them on your
computer from files in the Sandpit binaries. See [docs/install.md](docs/install.md#verify-a-release) to verify
a release.
