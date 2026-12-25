# Security policy

This page tells you how to report a vulnerability in Sandpit, and what you
can expect from the project. [docs/security.md](docs/security.md) has the
threat model: what Sandpit protects, how it protects it, and the risks that
stay.

## Report a vulnerability

Do not report a vulnerability in a public issue, a pull request or a
discussion.

1. Open the
   [private report form](https://github.com/itbm-labs/sandpit/security/advisories/new).
   You can also open the **Security** tab of the repository and select
   **Report a vulnerability**. Only the maintainers can see the report.
2. Give this information:
   - the version (`sandpit version`), the backend and the host
     (`sandpit doctor`),
   - the steps to reproduce the problem,
   - what an attacker can do with it.
3. Do not put real secrets, API keys or tokens in the report.

If GitHub does not show you the form,
[ask for a private report](https://github.com/itbm-labs/sandpit/issues/new?template=private_report.yml).
This request is a public issue, so it has no field for details. A
maintainer opens a private advisory with you, and you write your report
there.

## What you can expect

Sandpit is a small project. These are targets, not a contract:

| Step | Target |
| --- | --- |
| First answer | 5 working days |
| Result of our analysis, and a plan | 15 working days |
| Fix of a critical or high problem | 30 days after the analysis |
| Fix of another problem | The next release, and at most 90 days after the analysis |

We publish a GitHub security advisory with the fix. We give you credit,
unless you ask us not to. Keep the problem private until we publish the
advisory, or until 90 days after your report. When we need more time, we
ask you.

## Supported versions

Sandpit is before version 1.0. Only the latest release gets security fixes.
Until the first release, only the `main` branch gets them. Try to reproduce
the problem there before you report it.

## Scope

These are examples of security problems:

- Code in a sandbox reads or changes host files outside the workspace and
  the mounts that you gave, or runs a program on the host.
- Code in a sandbox gets a real secret value, or uses a secret with a host
  outside its binding.
- Traffic from a sandbox goes out without a policy decision, or reaches a
  host that the policy denies.
- Code in a sandbox reaches another sandbox, the daemon API, the host
  loopback interface, a private network or a cloud metadata address without
  a rule.
- A kit or an MCP server gets a permission that you did not approve.
- A client of a remote daemon does more than the scope of its token allows.
- Text or data from a sandbox runs code in the desktop app, in the terminal
  dashboard or in the CLI.
- A log, an event or an audit record contains a secret value.
- A person can change a release file or a base template with no sign of it.

These are usually not security problems of Sandpit:

- The items of
  [What Sandpit does not protect against](docs/security.md#what-sandpit-does-not-protect-against),
  for example data that leaves through a host that your policy allows.
- A bug in an agent, or in gVisor, libkrun, OpenVMM or the Linux kernel.
  Report it to that project. Also tell us when it lets code leave a
  sandbox, so that we can update.
- An attack that needs administrator rights on the host, or that starts
  from another program of your own user.

If you are not sure, send a private report.

## Safe harbour

You can test Sandpit on your own computers and accounts. When you act in
good faith and follow this page, we see your research as authorised. We do
not take legal action against you for it. Do not read or change data of
other people, and do not disturb services that you do not own.

## Check a release

There is no release yet. Each release will have signed checksums and an
attestation of its build. [Verify a release](docs/install.md#verify-a-release)
tells how to check them.
