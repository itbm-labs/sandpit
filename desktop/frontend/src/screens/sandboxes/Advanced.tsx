// <Advanced> has the other options of a new sandbox: the options that
// "sandpit create" has too. It is closed at first. The summary tells how many
// options the user changed, so that a closed section hides nothing.

import { type ReactNode, useId } from "react";
import { Field } from "../../components/Field.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { cacheNames, isExclusive } from "../../lib/caches.ts";
import { attempt, useCall } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { FeatureAgentConfig, FeaturePackageCaches, useFeature } from "../../lib/features.ts";
import { formatBytes } from "../../lib/format.ts";
import { type api, AppService, NetworkService, SystemService, TemplateService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { presetLabel } from "../policy/model.ts";
import { appliesTo, changedAdvanced, CreateLimits, type Form, hasConfig, type MountRow, type Problems } from "./create.ts";

export interface AdvancedProps {
  form: Form;
  onChange: (change: Partial<Form>) => void;
  /** problems are the problems that the user can see now. */
  problems: Problems;
  info: api.SystemInfo | null | undefined;
  open: boolean;
  onToggle: (open: boolean) => void;
  /** onError gets the error of the folder dialog. */
  onError: (err: AppError) => void;
}

/** maxTemplates is the most templates that the field suggests. */
const maxTemplates = 100;

/** defaultText returns a placeholder with the default of the settings. */
function defaultText(value: string | undefined): string {
  return value ? `Default: ${value}` : "Default of the settings";
}

function sizeDefault(bytes: number | null | undefined): string {
  return defaultText(bytes ? formatBytes(bytes) : undefined);
}

function Group({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();
  return (
    <div className="form-group" role="group" aria-labelledby={id}>
      <h3 id={id}>{title}</h3>
      {children}
    </div>
  );
}

export function Advanced({ form, onChange, problems, info, open, onToggle, onError }: AdvancedProps) {
  const { data: settings } = useCall(() => SystemService.DaemonSettings(), []);
  const { data: templates } = useCall(() => TemplateService.List(), []);
  const { data: policy } = useCall(() => NetworkService.Policy(), []);
  const configs = useFeature(FeatureAgentConfig);
  const caches = useFeature(FeaturePackageCaches);
  const applies = appliesTo(form.mode);
  const changed = changedAdvanced(form);
  const text = (key: "template" | "cpus" | "memory" | "disk" | "args" | "worktree" | "kits" | "env" | "shadows") => ({
    value: form[key],
    onChange: (e: { target: { value: string } }) => onChange({ [key]: e.target.value }),
    autoComplete: "off",
    autoCapitalize: "off",
    spellCheck: false,
  });
  const preset = presetLabel(policy?.default);
  return (
    <details className="fold" open={open} onToggle={(e) => onToggle(e.currentTarget.open)} data-testid="advanced">
      <summary>
        Advanced{" "}
        {changed > 0 ? (
          <span className="muted" data-testid="advanced-changed">
            ({changed} changed)
          </span>
        ) : null}
      </summary>
      <div className="fold-body">
        <Group title="Template and resources">
          <Field id="ns-template" label="Template" problem={problems.template} help="An image from a container registry, or a template of this list. Leave the field empty to use the template of the agent.">
            {(control) => <input {...control} {...text("template")} className="input mono" list="ns-templates" placeholder="Agent default" />}
          </Field>
          <datalist id="ns-templates">
            {(templates ?? []).slice(0, maxTemplates).map((t) => (
              <option key={t.id} value={cleanText(t.ref, Limits.path)} />
            ))}
          </datalist>
          <Field
            id="ns-kits"
            label="Kits"
            problem={problems.kits}
            help="One kit on each line: REF or REF,NAME=VALUE. The first kit gives the image, and the others add to it. The app asks you before a kit gets a permission."
          >
            {(control) => <textarea {...control} {...text("kits")} className="input mono" rows={2} placeholder="ghcr.io/acme/kits/node:22" />}
          </Field>
          <div className="form-cols">
            <Field id="ns-cpus" label="CPUs" problem={problems.cpus}>
              {(control) => <input {...control} {...text("cpus")} className="input" inputMode="numeric" placeholder={defaultText(settings?.resources?.cpus ? String(settings.resources.cpus) : undefined)} />}
            </Field>
            <Field id="ns-memory" label="Memory" problem={problems.memory}>
              {(control) => <input {...control} {...text("memory")} className="input" placeholder={sizeDefault(settings?.resources?.memory_bytes)} />}
            </Field>
            <Field id="ns-disk" label="Disk" problem={problems.disk}>
              {(control) => <input {...control} {...text("disk")} className="input" placeholder={sizeDefault(settings?.resources?.disk_bytes)} />}
            </Field>
          </div>
        </Group>
        <Group title="Agent">
          <Field
            id="ns-env"
            label="Environment variables"
            problem={problems.env}
            help="One NAME=VALUE on each line. The agent can read each value. For a password or a key, use the Secrets screen: the agent then gets only a placeholder."
          >
            {(control) => <textarea {...control} {...text("env")} className="input mono" rows={2} placeholder="NODE_ENV=development" />}
          </Field>
          <Field id="ns-args" label="Agent arguments" problem={problems.args} help="The arguments for each start of the agent. Use quotes around an argument with a space.">
            {(control) => <input {...control} {...text("args")} className="input mono" placeholder={form.agent === "claude" ? "--continue" : ""} />}
          </Field>
          {configs && hasConfig(form.agent) ? (
            <Field
              id="ns-agentConfig"
              label="Your own configuration of the agent"
              help="The sandbox can get a read-only copy of your own instructions, skills and commands for the agent. It never gets your logins, settings or hooks."
            >
              {(control) => (
                <select {...control} className="input" value={form.agentConfig} onChange={(e) => onChange({ agentConfig: e.target.value as Form["agentConfig"] })}>
                  <option value="">{settings?.agent_config === "share" ? "Default of the settings (share a copy)" : "Default of the settings (do not share)"}</option>
                  <option value="share">Share a copy</option>
                  <option value="off">Do not share</option>
                </select>
              )}
            </Field>
          ) : null}
        </Group>
        <Group title="Folders">
          <Mounts rows={form.mounts} onChange={(mounts) => onChange({ mounts })} problem={problems.mounts} writable={applies.writableMounts} onError={onError} />
          {applies.shadows ? (
            <Field
              id="ns-shadows"
              label="Shadow folders"
              problem={problems.shadows}
              help="One path in the workspace on each line. The sandbox gets its own empty folder there, and your folder does not change."
            >
              {(control) => <textarea {...control} {...text("shadows")} className="input mono" rows={2} placeholder="node_modules" />}
            </Field>
          ) : null}
          {applies.worktree ? (
            <Field
              id="ns-worktree"
              label="New Git worktree branch"
              problem={problems.worktree}
              help="Sandpit makes a worktree with this branch on your computer, and the sandbox uses it as its workspace. For a private clone, select the mode Clone."
            >
              {(control) => <input {...control} {...text("worktree")} className="input mono" placeholder="feature/login" />}
            </Field>
          ) : null}
        </Group>
        {caches ? (
          <Group title="Package caches">
            <Caches form={form} onChange={onChange} problem={problems.caches} />
          </Group>
        ) : null}
        <Group title="Access">
          <Field
            id="ns-network"
            label="Network"
            warning={
              form.network === "allow-all"
                ? "The agent can send the files of the sandbox to any host on the internet."
                : form.network === "deny-all"
                  ? "The agent cannot reach its model either. Use this for a shell with no network."
                  : undefined
            }
            help="The choice becomes a rule for this sandbox only. You can remove it on the Settings tab of the sandbox."
          >
            {(control) => (
              <select {...control} className="input" value={form.network} onChange={(e) => onChange({ network: e.target.value as Form["network"] })}>
                <option value="">{preset ? `Policy of this computer (${preset})` : "Policy of this computer"}</option>
                <option value="allow-all">Allow all hosts</option>
                <option value="deny-all">Block all hosts</option>
              </select>
            )}
          </Field>
          <SSHAgent form={form} onChange={onChange} problem={problems.sshAgent} info={info} />
          <div className="field" data-field="ns-mcp">
            <label className="check">
              <input id="ns-mcp" type="checkbox" checked={form.mcp && settings?.mcp_gateway !== false} disabled={settings?.mcp_gateway === false} onChange={(e) => onChange({ mcp: e.target.checked })} />
              Give the agent the MCP servers of Sandpit
            </label>
            {settings?.mcp_gateway === false ? <span className="help">The MCP gateway is off in the settings of the daemon.</span> : null}
          </div>
        </Group>
      </div>
    </details>
  );
}

interface MountsProps {
  rows: readonly MountRow[];
  onChange: (rows: MountRow[]) => void;
  problem?: string;
  /** writable tells that the mode lets a sandbox change an extra folder. */
  writable: boolean;
  onError: (err: AppError) => void;
}

function Mounts({ rows, onChange, problem, writable, onError }: MountsProps) {
  const set = (i: number, change: Partial<MountRow>) => onChange(rows.map((r, n) => (n === i ? { ...r, ...change } : r)));
  const pick = async (i: number) => {
    const r = await attempt(AppService.PickFolder("Select a folder for the sandbox"));
    if (r.error) {
      onError(r.error);
    } else if (r.value) {
      set(i, { source: r.value });
    }
  };
  return (
    <div className="field" role="group" aria-labelledby="ns-mounts-label" aria-describedby={problem ? "ns-mounts-problem ns-mounts-help" : "ns-mounts-help"} data-field="ns-mounts">
      <span className="label" id="ns-mounts-label">
        More folders
      </span>
      {rows.map((r, i) => (
        <div className="mount-row" key={i} data-testid="mount-row">
          <div className="row">
            <input
              id={i === 0 ? "ns-mounts" : undefined}
              className="input mono grow"
              aria-label={`Folder ${i + 1}`}
              value={r.source}
              onChange={(e) => set(i, { source: e.target.value })}
              placeholder="~/docs"
              autoComplete="off"
              autoCapitalize="off"
              spellCheck={false}
            />
            <button type="button" className="btn" aria-label={`Select folder ${i + 1}`} onClick={() => void pick(i)}>
              Select…
            </button>
            <button type="button" className="btn" aria-label={`Remove folder ${i + 1}`} onClick={() => onChange(rows.filter((_, n) => n !== i))}>
              Remove
            </button>
          </div>
          <div className="row">
            <input
              className="input mono grow"
              aria-label={`Path of folder ${i + 1} in the sandbox`}
              value={r.destination}
              onChange={(e) => set(i, { destination: e.target.value })}
              placeholder="The same path in the sandbox"
              autoComplete="off"
              autoCapitalize="off"
              spellCheck={false}
            />
            <label className="check">
              <input type="checkbox" checked={r.readOnly || !writable} disabled={!writable} onChange={(e) => set(i, { readOnly: e.target.checked })} aria-label={`Folder ${i + 1} is read-only`} />
              Read-only
            </label>
          </div>
        </div>
      ))}
      {problem ? (
        <p className="field-error" id="ns-mounts-problem">
          {problem}
        </p>
      ) : null}
      <div>
        <button
          type="button"
          className="btn small"
          id={rows.length === 0 ? "ns-mounts" : undefined}
          disabled={rows.length >= CreateLimits.maxMounts}
          // The agent reads most extra folders, and does not change them.
          onClick={() => onChange([...rows, { source: "", destination: "", readOnly: true }])}
        >
          Add a folder
        </button>
      </div>
      <span className="help" id="ns-mounts-help">
        {writable ? "The sandbox gets these folders of your computer too." : "The sandbox gets these folders of your computer too. In the mode Review, they are read-only."}
      </span>
    </div>
  );
}

interface CachesProps {
  form: Form;
  onChange: (change: Partial<Form>) => void;
  problem?: string;
}

function Caches({ form, onChange, problem }: CachesProps) {
  const described = problem ? "ns-caches-problem ns-caches-help" : "ns-caches-help";
  return (
    <>
      <div className="field" role="group" aria-label="Package managers" aria-describedby={described} data-field="ns-caches">
        <div className="cache-names">
          {cacheNames.map((name, i) => (
            <label key={name} className="check">
              <input
                id={i === 0 ? "ns-caches" : undefined}
                type="checkbox"
                checked={form.caches.includes(name)}
                // The names stay in the order of the list.
                onChange={(e) => onChange({ caches: cacheNames.filter((n) => (n === name ? e.target.checked : form.caches.includes(n))) })}
              />
              <span className="mono">{name}</span>
            </label>
          ))}
        </div>
        {problem ? (
          <p className="field-error" id="ns-caches-problem">
            {problem}
          </p>
        ) : null}
        <span className="help" id="ns-caches-help">
          The sandbox keeps the downloads of these package managers in a folder on this computer, and shares it with other sandboxes. A sandbox can change the packages in a cache, so share a cache
          only between sandboxes that you trust to the same degree. You cannot change the caches after you make the sandbox.
          {form.caches.some(isExclusive) ? " Only one running sandbox at a time can use a Cargo, Maven or Gradle cache." : ""}
        </span>
      </div>
      {form.caches.length > 0 ? (
        <Field
          id="ns-cacheScope"
          label="Share the caches with"
          warning={form.cacheScope === "all" ? "Code in a sandbox of one project can then change the packages of each other project." : undefined}
        >
          {(control) => (
            <select {...control} className="input" value={form.cacheScope} onChange={(e) => onChange({ cacheScope: e.target.value as Form["cacheScope"] })}>
              <option value="">The sandboxes of this project</option>
              <option value="all">The sandboxes of all projects</option>
            </select>
          )}
        </Field>
      ) : null}
    </>
  );
}

interface SSHAgentProps {
  form: Form;
  onChange: (change: Partial<Form>) => void;
  problem?: string;
  info: api.SystemInfo | null | undefined;
}

function SSHAgent({ form, onChange, problem, info }: SSHAgentProps) {
  const agent = info?.ssh_agent;
  const keys = (agent?.keys ?? []).filter((k) => k.fingerprint || k.comment);
  const available = agent?.available === true && keys.length > 0;
  return (
    <div className="field" data-field="ns-sshAgent">
      <label className="check">
        <input id="ns-sshAgent" type="checkbox" checked={form.sshAgent} disabled={!available && !form.sshAgent} onChange={(e) => onChange({ sshAgent: e.target.checked })} />
        Let the agent sign with SSH keys of this computer
      </label>
      {available ? null : (
        <span className="help">
          {info && !agent?.available ? "The daemon finds no SSH agent." : info ? "The SSH agent has no keys. Add a key with ssh-add." : "The daemon did not tell its SSH keys."}
          {agent?.error ? (
            <>
              {" "}
              <Untrusted value={agent.error} max={Limits.message} />
            </>
          ) : null}
        </span>
      )}
      {form.sshAgent ? (
        <div className="check-list" role="group" aria-label="SSH keys" data-testid="ssh-keys">
          {keys.map((k) => {
            const id = (k.fingerprint || k.comment) as string;
            return (
              <label key={id} className="check">
                <input
                  type="checkbox"
                  checked={form.sshKeys.includes(id)}
                  onChange={(e) => onChange({ sshKeys: e.target.checked ? [...form.sshKeys, id] : form.sshKeys.filter((x) => x !== id) })}
                />
                <span>
                  <Untrusted value={k.comment || "Key with no comment"} max={128} />{" "}
                  <span className="muted mono ssh-print">
                    <Untrusted value={[k.type, k.fingerprint].filter(Boolean).join(" ")} max={128} />
                  </span>
                </span>
              </label>
            );
          })}
        </div>
      ) : null}
      {problem ? <p className="field-error">{problem}</p> : null}
      {form.sshAgent ? (
        <>
          <label className="check">
            <input type="checkbox" checked={form.sshConfirm} onChange={(e) => onChange({ sshConfirm: e.target.checked })} />
            Ask me before each signature
          </label>
          {form.sshConfirm ? null : <p className="field-warn">The agent can then use the keys at any time, for example to push to your repositories.</p>}
        </>
      ) : null}
    </div>
  );
}
