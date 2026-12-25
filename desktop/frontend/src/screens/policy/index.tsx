// The Network policy screen: the preset (the default policy), the global
// rules with their source, a form for a new rule, and a box that tests a
// URL against the policy. The rules of one sandbox are on the Settings tab
// of that sandbox. When an organisation policy is in use, a banner at the
// top shows it, the rules of the organisation have a lock, and the presets
// that the organisation does not allow cannot be selected.
//
// Hosts, paths, reasons and the policy file path come from the daemon, so
// they show only through <Untrusted>.

import { type FormEvent, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, useCall } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { useEvents } from "../../lib/events.ts";
import { href, pathFor } from "../../lib/router.ts";
import { type api, NetworkService, SandboxService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import type { ScreenProps } from "../../routes.tsx";
import {
  checkProblem,
  decisionLabel,
  emptyRuleForm,
  globalRules,
  isPreset,
  MaxURLLength,
  Methods,
  type PresetInfo,
  presetBlock,
  Presets,
  removeBlock,
  ruleFromForm,
  ruleHosts,
  ruleRequests,
  type RuleForm,
  sourceLabel,
  wildcardHosts,
} from "./model.ts";
import { LockIcon, OrgBanner } from "./OrgBanner.tsx";
import "./policy.css";

/** OrgPolicyEvent is the type of the daemon event that tells that the organisation policy changed. */
const OrgPolicyEvent = "org.policy";

type PresetValue = PresetInfo["value"];

/** daemonDown tells that the daemon answered that it is down. Until the first answer, the screen takes it as up. */
function daemonDown(d: { known: boolean; connected: boolean }): boolean {
  return d.known && !d.connected;
}

function PresetSection({
  policy,
  org,
  onChanged,
}: {
  policy: api.Policy | undefined;
  org: api.OrgPolicy | undefined;
  onChanged: (p: api.Policy) => void;
}) {
  const daemon = useDaemon();
  const current = isPreset(policy?.default) ? policy.default : null;
  const [choice, setChoice] = useState<PresetValue | null>(null);
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const selected = choice ?? current;
  const changed = selected !== null && selected !== current;
  // A new organisation policy can block the preset that the user selected
  // before. The daemon then refuses it, so the app does not send it.
  const selectedBlock = changed && selected ? presetBlock(selected, org) : "";

  const apply = async () => {
    if (!selected) {
      return;
    }
    setAsking(false);
    setBusy(true);
    setError(null);
    const r = await attempt(NetworkService.SetPreset(selected));
    setBusy(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    setChoice(null);
    if (r.value) {
      onChanged(r.value);
    }
  };

  return (
    <section className="policy-section" aria-labelledby="preset-title" data-testid="preset-section">
      <h2 id="preset-title">Preset</h2>
      <p className="muted">
        The preset decides about each host that no rule matches. In all presets, deny rules win, and the blocked private address ranges stay blocked.
        {policy?.preset_version ? ` Preset version ${policy.preset_version}.` : ""}
      </p>
      {error ? <ErrorNote error={error} title="Cannot change the preset" onDismiss={() => setError(null)} /> : null}
      <fieldset className="preset-list" disabled={busy || !policy}>
        <legend className="sr-only">Preset</legend>
        {Presets.map((p) => {
          const block = presetBlock(p.value, org);
          return (
            <label
              key={p.value}
              className={`preset ${selected === p.value ? "chosen" : ""} ${block ? "blocked" : ""}`}
              data-testid={`preset-${p.value}`}
              data-blocked={block ? "yes" : "no"}
            >
              <input
                type="radio"
                name="preset"
                value={p.value}
                checked={selected === p.value}
                disabled={block !== ""}
                onChange={() => {
                  if (block === "") {
                    setChoice(p.value);
                  }
                }}
              />
              <span>
                <span className="preset-name">
                  <strong>{p.label}</strong>
                  {current === p.value ? <span className="badge info">In use</span> : null}
                </span>
                <span className="help">{p.help}</span>
                {block ? (
                  <span className="help preset-block" data-testid="preset-block">
                    <LockIcon />
                    {block}
                  </span>
                ) : null}
              </span>
            </label>
          );
        })}
      </fieldset>
      {selected === "allow-all" ? (
        <div className="note warn" role="note" data-testid="allow-all-warning">
          <p>With Allow all, an agent can send your code and your data to any public host.</p>
        </div>
      ) : null}
      <div className="toolbar">
        <button
          type="button"
          className="btn primary"
          disabled={!changed || selectedBlock !== "" || busy || daemonDown(daemon)}
          title={selectedBlock || undefined}
          onClick={() => (selected === "allow-all" ? setAsking(true) : void apply())}
          data-testid="preset-apply"
        >
          Use this preset
        </button>
        {changed ? (
          <button type="button" className="btn" disabled={busy} onClick={() => setChoice(null)}>
            Cancel
          </button>
        ) : null}
      </div>
      {asking ? (
        <ConfirmDialog title="Allow all hosts?" confirmLabel="Allow all" danger onConfirm={() => void apply()} onCancel={() => setAsking(false)}>
          <p>Each sandbox can then connect to each public host that no deny rule names.</p>
        </ConfirmDialog>
      ) : null}
    </section>
  );
}

function RulesSection({ sandboxes, presetChanges }: { sandboxes: api.Sandbox[]; presetChanges: number }) {
  const daemon = useDaemon();
  const [withPreset, setWithPreset] = useState(false);
  // A new preset has other preset rules, and a new organisation policy has
  // other locked rules, so the list loads again after a change.
  const rules = useCall(() => NetworkService.Rules("", withPreset), [withPreset, presetChanges]);
  const [busy, setBusy] = useState("");
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [form, setForm] = useState<RuleForm>(emptyRuleForm);
  const [tried, setTried] = useState(false);
  const [added, setAdded] = useState<api.PolicyRule | null>(null);
  const list = globalRules(rules.data ?? []);
  const checked = ruleFromForm(form);
  const wild = wildcardHosts(form);

  const remove = async (r: api.PolicyRule) => {
    setBusy(r.id);
    setFailure(null);
    const res = await attempt(NetworkService.RemoveRule(r.id));
    setBusy("");
    if (res.error) {
      setFailure({ title: "Cannot remove the rule", error: res.error });
      return;
    }
    rules.reload();
  };

  const add = async (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (!checked.rule) {
      return;
    }
    setBusy("add");
    setFailure(null);
    setAdded(null);
    const res = await attempt(NetworkService.AddRule(checked.rule));
    setBusy("");
    if (res.error) {
      setFailure({ title: "Cannot add the rule", error: res.error });
      return;
    }
    setAdded(res.value ?? null);
    setForm(emptyRuleForm);
    setTried(false);
    rules.reload();
  };

  const toggleMethod = (m: string) => setForm((f) => ({ ...f, methods: f.methods.includes(m) ? f.methods.filter((x) => x !== m) : [...f.methods, m] }));

  return (
    <section className="policy-section" aria-labelledby="rules-title" data-testid="rules-section">
      <h2 id="rules-title">Global rules</h2>
      <p className="muted">These rules apply to all sandboxes. The rules of one sandbox are on the Settings tab of that sandbox.</p>
      <div className="tab-toolbar">
        <label className="row">
          <input type="checkbox" checked={withPreset} onChange={(e) => setWithPreset(e.target.checked)} data-testid="show-preset" />
          <span>Show the rules of the preset</span>
        </label>
        <button type="button" className="btn small" onClick={() => rules.reload()}>
          Refresh
        </button>
      </div>
      {rules.error ? <ErrorNote error={rules.error} title="Cannot list the rules" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      <div className="table-wrap">
        <table className="table" data-low="6" data-mid="2" data-testid="global-rules">
          <thead>
            <tr>
              <th scope="col">Decision</th>
              <th scope="col">Kind</th>
              <th scope="col">Hosts</th>
              <th scope="col">Requests</th>
              <th scope="col">Source</th>
              <th scope="col">ID</th>
              <th scope="col" className="num actions-cell">
                <span className="muted">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {list.map((r) => {
              const block = removeBlock(r);
              return (
                <tr key={r.id} data-testid="global-rule" data-source={typeof r.source === "string" ? r.source : ""} data-locked={r.locked ? "yes" : "no"}>
                  <td>
                    <span className={`badge ${r.decision === "allow" ? "ok" : "bad"}`}>{r.decision === "allow" ? "Allow" : "Deny"}</span>
                  </td>
                  <td>{r.kind === "http" ? "HTTP" : "Network"}</td>
                  <td>
                    <span className="cell-wrap mono" title={cleanText(ruleHosts(r), Limits.message)}>
                      <Untrusted value={ruleHosts(r)} max={Limits.message} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-wrap" title={cleanText(ruleRequests(r), Limits.message)}>
                      <Untrusted value={ruleRequests(r)} max={Limits.message} empty="All" />
                    </span>
                  </td>
                  <td>
                    <span className="badge" data-testid="rule-source">
                      {sourceLabel(r.source)}
                    </span>
                    {r.locked ? (
                      <span className="badge warn locked" title={block || undefined} data-testid="rule-locked">
                        <LockIcon />
                        Locked
                      </span>
                    ) : null}
                  </td>
                  <td>
                    <span className="cell-clip narrow mono">
                      <Untrusted value={r.id} max={Limits.short} />
                    </span>
                  </td>
                  <td className="actions-cell">
                    <div className="actions">
                      <button
                        type="button"
                        className="btn small"
                        disabled={block !== "" || busy !== "" || daemonDown(daemon)}
                        title={block || undefined}
                        onClick={() => void remove(r)}
                        aria-label={`Remove the rule ${r.id}`}
                      >
                        Remove
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}
            {list.length === 0 ? (
              <tr>
                <td colSpan={7} className="empty">
                  {rules.loading && !rules.data ? "Loading…" : "No global rules."}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>

      <form className="rule-form" onSubmit={(e) => void add(e)} aria-labelledby="add-rule-title" data-testid="rule-form">
        <h3 id="add-rule-title">Add a rule</h3>
        <div className="rule-form-row">
          <div className="field">
            <label htmlFor="rule-decision">Decision</label>
            <select
              id="rule-decision"
              className="input"
              value={form.decision}
              onChange={(e) => setForm((f) => ({ ...f, decision: e.target.value === "deny" ? "deny" : "allow" }))}
            >
              <option value="allow">Allow</option>
              <option value="deny">Deny</option>
            </select>
          </div>
          <div className="field">
            <label htmlFor="rule-kind">Kind</label>
            <select
              id="rule-kind"
              className="input"
              value={form.kind}
              onChange={(e) => setForm((f) => ({ ...f, kind: e.target.value === "http" ? "http" : "network" }))}
            >
              <option value="network">Network: all traffic to the hosts</option>
              <option value="http">HTTP: only some methods and paths</option>
            </select>
          </div>
          <div className="field">
            <label htmlFor="rule-sandbox">Applies to</label>
            <select id="rule-sandbox" className="input" value={form.sandbox} onChange={(e) => setForm((f) => ({ ...f, sandbox: e.target.value }))}>
              <option value="">All sandboxes</option>
              {sandboxes.map((s) => (
                <option key={s.id} value={s.id}>
                  {`Only ${cleanText(s.name, 64)}`}
                </option>
              ))}
            </select>
          </div>
        </div>
        <div className="field">
          <label htmlFor="rule-hosts">Hosts</label>
          <input
            id="rule-hosts"
            className="input mono"
            value={form.hosts}
            onChange={(e) => setForm((f) => ({ ...f, hosts: e.target.value }))}
            placeholder="api.example.com, *.example.org, 203.0.113.0/24, github.com:22"
            maxLength={8192}
            spellCheck={false}
            autoComplete="off"
          />
          <span className="help">
            Separate the hosts with commas or spaces. A host without a port matches all ports. *.example.com matches one subdomain level, and
            **.example.com matches all levels.
          </span>
        </div>
        {form.kind === "http" ? (
          <>
            <fieldset className="field methods">
              <legend className="label">Methods</legend>
              <div className="method-list">
                {Methods.map((m) => (
                  <label key={m} className="row">
                    <input type="checkbox" checked={form.methods.includes(m)} onChange={() => toggleMethod(m)} />
                    <span className="mono">{m}</span>
                  </label>
                ))}
              </div>
              <span className="help">Select no method to match all methods.</span>
            </fieldset>
            <div className="field">
              <label htmlFor="rule-paths">Paths</label>
              <input
                id="rule-paths"
                className="input mono"
                value={form.paths}
                onChange={(e) => setForm((f) => ({ ...f, paths: e.target.value }))}
                placeholder="/repos/*, /user"
                maxLength={8192}
                spellCheck={false}
                autoComplete="off"
              />
              <span className="help">Leave the paths empty to match all paths. For a host with an HTTP rule, the gateway decrypts the TLS traffic.</span>
            </div>
          </>
        ) : null}
        {wild.length > 0 && form.decision === "allow" ? (
          <div className="note warn" role="note" data-testid="wildcard-warning">
            <p>
              The pattern <Untrusted value={wild[0]} max={Limits.short} className="mono" /> matches more than one host. Allow only the hosts that you
              need.
            </p>
          </div>
        ) : null}
        {tried && checked.problem ? (
          <p className="field-error" data-testid="rule-problem">
            {checked.problem}
          </p>
        ) : null}
        <div className="toolbar">
          <button type="submit" className="btn primary" disabled={busy !== "" || daemonDown(daemon)} data-testid="rule-add">
            Add the rule
          </button>
        </div>
        {added ? (
          <div className="note info" role="status" data-testid="rule-added">
            <p>
              Sandpit added the rule <Untrusted value={added.id} max={Limits.short} className="mono" /> for{" "}
              <Untrusted value={ruleHosts(added)} max={Limits.message} className="mono" />.
            </p>
            <button type="button" className="btn small" onClick={() => setAdded(null)}>
              Close
            </button>
          </div>
        ) : null}
      </form>
    </section>
  );
}

function CheckSection({ sandboxes }: { sandboxes: api.Sandbox[] }) {
  const daemon = useDaemon();
  const [url, setURL] = useState("");
  const [sandbox, setSandbox] = useState("");
  const [busy, setBusy] = useState(false);
  const [tried, setTried] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const [result, setResult] = useState<api.PolicyCheckResult | null>(null);
  const problem = checkProblem(url);

  const test = async (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (problem) {
      return;
    }
    setBusy(true);
    setError(null);
    setResult(null);
    const req: api.PolicyCheckRequest = { url: url.trim() };
    if (sandbox !== "") {
      req.sandbox = sandbox;
    }
    const r = await attempt(NetworkService.Check(req));
    setBusy(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    setResult(r.value ?? null);
  };

  const d = result ? decisionLabel(result.decision) : null;
  return (
    <section className="policy-section" aria-labelledby="check-title" data-testid="check-section">
      <h2 id="check-title">Test a URL</h2>
      <p className="muted">See what the policy decides for a request to a URL. The test sends no request.</p>
      <form className="inline-form" onSubmit={(e) => void test(e)} data-testid="check-form">
        <div className="field grow">
          <label htmlFor="check-url">URL</label>
          <input
            id="check-url"
            className="input mono"
            value={url}
            onChange={(e) => setURL(e.target.value)}
            placeholder="https://api.github.com/user"
            maxLength={MaxURLLength}
            spellCheck={false}
            autoComplete="off"
          />
        </div>
        <div className="field">
          <label htmlFor="check-sandbox">Sandbox</label>
          <select id="check-sandbox" className="input" value={sandbox} onChange={(e) => setSandbox(e.target.value)}>
            <option value="">Global rules only</option>
            {sandboxes.map((s) => (
              <option key={s.id} value={s.id}>
                {cleanText(s.name, 64)}
              </option>
            ))}
          </select>
        </div>
        <button type="submit" className="btn primary" disabled={busy || daemonDown(daemon)} data-testid="check-run">
          Test
        </button>
      </form>
      {tried && problem ? <p className="field-error">{problem}</p> : null}
      {error ? <ErrorNote error={error} title="Cannot test the URL" onDismiss={() => setError(null)} /> : null}
      {result && d ? (
        <div className="check-result" role="status" data-testid="check-result" data-decision={typeof result.decision === "string" ? result.decision : ""}>
          <p>
            <span className={`badge ${d.style}`}>{d.label}</span>{" "}
            <Untrusted value={result.host} max={Limits.short} className="mono" />
            <span className="mono">:{result.port}</span>
          </p>
          <dl className="details">
            <dt>Rule</dt>
            <dd className="mono">
              <Untrusted value={result.rule_id} max={Limits.short} empty="None" />
            </dd>
            {result.rule ? (
              <>
                <dt>Hosts of the rule</dt>
                <dd className="mono">
                  <Untrusted value={ruleHosts(result.rule)} max={Limits.message} />
                </dd>
                <dt>Source</dt>
                <dd>{sourceLabel(result.rule.source)}</dd>
              </>
            ) : null}
            <dt>Reason</dt>
            <dd>
              <Untrusted value={result.reason} max={Limits.message} />
            </dd>
            <dt>TLS</dt>
            <dd>{result.intercept ? "The gateway decrypts the TLS traffic to this host." : "The gateway does not decrypt the TLS traffic to this host."}</dd>
            {result.org ? (
              <>
                <dt>Organisation</dt>
                <dd data-testid="check-org">
                  <LockIcon />
                  The organisation policy made this decision. You cannot change it with a rule.
                </dd>
              </>
            ) : null}
          </dl>
        </div>
      ) : null}
    </section>
  );
}

export default function PolicyScreen(_props: ScreenProps) {
  const policy = useCall(() => NetworkService.Policy(), []);
  const org = useCall(() => NetworkService.OrgPolicy(), []);
  const [changed, setChanged] = useState<api.Policy | null>(null);
  const [presetChanges, setPresetChanges] = useState(0);
  // A new organisation policy can change the preset, the approvals and the
  // locked rules, so all parts load again.
  const orgChanged = () => {
    org.reload();
    policy.reload();
    setChanged(null);
    setPresetChanges((n) => n + 1);
  };
  useEvents({ types: [OrgPolicyEvent] }, orgChanged, orgChanged);
  const list = useCall(() => SandboxService.List(), []);
  const sandboxes = (list.data ?? []).map((r) => r.sandbox).filter((s): s is api.Sandbox => !!s && typeof s.id === "string");
  const current = changed ?? policy.data ?? undefined;

  return (
    <Page
      title="Network policy"
      testId="screen-policy"
      subtitle={
        current?.file ? (
          <>
            Policy file: <Untrusted value={current.file} max={Limits.path} className="mono" />
          </>
        ) : (
          "The rules that decide which hosts the sandboxes can reach."
        )
      }
      actions={
        <a className="btn" href={href(pathFor("/approvals"))}>
          Approvals
        </a>
      }
    >
      <OrgBanner org={org.data ?? undefined} error={org.error} onChanged={orgChanged} />
      {policy.error ? <ErrorNote error={policy.error} title="Cannot load the policy" /> : null}
      <PresetSection
        policy={current}
        org={org.data ?? undefined}
        onChanged={(p) => {
          setChanged(p);
          setPresetChanges((n) => n + 1);
        }}
      />
      <RulesSection sandboxes={sandboxes} presetChanges={presetChanges} />
      <CheckSection sandboxes={sandboxes} />
    </Page>
  );
}
