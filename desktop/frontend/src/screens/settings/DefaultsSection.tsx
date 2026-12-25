// The Defaults part of the Settings screen: the default backend and the
// default resources of new sandboxes, and the share of the agent
// configuration of the user, in the settings file of the daemon.
// Save sends only the fields that changed. An empty field is the default
// of the host.

import { type FormEvent, useCallback, useEffect, useId, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { FeatureAgentConfig } from "../../lib/features.ts";
import { type api, SystemService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { backendOptions, type DefaultsForm, defaultsForm, defaultsUpdate, SettingsLimits } from "./model.ts";
import { registerSection } from "./sections.ts";

export function DefaultsSection() {
  const ids = useId();
  const daemon = useDaemon();
  const offline = daemon.known && !daemon.connected;
  const [settings, setSettings] = useState<api.DaemonSettings | null>(null);
  const [info, setInfo] = useState<api.SystemInfo | null>(null);
  const [form, setForm] = useState<DefaultsForm | null>(null);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const [note, setNote] = useState("");
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const [s, i] = await Promise.all([attempt(SystemService.DaemonSettings()), attempt(SystemService.Info())]);
    if (!live.current) {
      return;
    }
    if (s.error || !s.value) {
      setLoadError(s.error ?? null);
      return;
    }
    setLoadError(null);
    setSettings(s.value);
    setForm(defaultsForm(s.value));
    setInfo(i.value ?? null);
  }, []);

  useEffect(() => {
    if (!offline) {
      void load();
    }
  }, [load, offline]);

  if (offline) {
    return (
      <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-defaults">
        <h2 id={`${ids}-title`}>Defaults</h2>
        <p className="note warn">The daemon does not run. Start it in the Daemon part to change the defaults.</p>
      </section>
    );
  }

  const check = settings && form ? defaultsUpdate(settings, form) : { update: null, problem: "" };
  const options = backendOptions(info, settings?.backend ?? "auto");
  const chosen = options.find((o) => o.value === form?.backend);

  const change = <K extends keyof DefaultsForm>(k: K, v: DefaultsForm[K]) => {
    setNote("");
    setForm((f) => (f ? { ...f, [k]: v } : f));
  };

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (!check.update || check.problem || saving) {
      return;
    }
    setSaving(true);
    setError(null);
    const r = await attempt(SystemService.UpdateDaemonSettings(check.update));
    if (!live.current) {
      return;
    }
    setSaving(false);
    if (r.error || !r.value) {
      setError(r.error ?? { code: "internal", message: "The daemon did not answer.", hint: "" });
      return;
    }
    setSettings(r.value);
    setForm(defaultsForm(r.value));
    setNote("Saved the defaults. They apply to new sandboxes.");
  };

  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-defaults">
      <h2 id={`${ids}-title`}>Defaults</h2>
      <p className="muted">These values apply to new sandboxes. A sandbox can set other values when you create it.</p>
      <ErrorNote error={loadError} title="Cannot read the settings" />
      {form && settings ? (
        <form className="settings-form" onSubmit={(e) => void save(e)}>
          <div className="field">
            <label htmlFor={`${ids}-backend`}>Backend</label>
            <select
              id={`${ids}-backend`}
              className="input settings-medium"
              value={form.backend}
              onChange={(e) => change("backend", e.target.value)}
              data-testid="defaults-backend"
            >
              {options.map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                  {o.available ? "" : " (not available)"}
                </option>
              ))}
            </select>
            {chosen && !chosen.available ? (
              <p className="help" data-testid="defaults-backend-reason">
                <Untrusted value={chosen.reason || "The daemon cannot use this backend on this computer."} max={Limits.message} />
              </p>
            ) : form.backend === "auto" ? (
              <p className="help">The daemon selects the best backend that it can use.</p>
            ) : null}
          </div>
          <div className="settings-grid">
            <div className="field">
              <label htmlFor={`${ids}-cpus`}>CPUs</label>
              <input
                id={`${ids}-cpus`}
                className="input"
                inputMode="numeric"
                value={form.cpus}
                onChange={(e) => change("cpus", e.target.value)}
                placeholder="Host default"
                data-testid="defaults-cpus"
              />
            </div>
            <div className="field">
              <label htmlFor={`${ids}-memory`}>Memory (GiB)</label>
              <input
                id={`${ids}-memory`}
                className="input"
                inputMode="decimal"
                value={form.memory}
                onChange={(e) => change("memory", e.target.value)}
                placeholder="Host default"
                data-testid="defaults-memory"
              />
            </div>
            <div className="field">
              <label htmlFor={`${ids}-disk`}>Disk (GiB)</label>
              <input
                id={`${ids}-disk`}
                className="input"
                inputMode="decimal"
                value={form.disk}
                onChange={(e) => change("disk", e.target.value)}
                placeholder="Host default"
                data-testid="defaults-disk"
              />
            </div>
          </div>
          <p className="help">
            Leave a field empty to use the default of the host. CPUs: at most {SettingsLimits.maxCPUs}. Memory: at least 0.25 GiB. Disk: at
            least 1 GiB.
          </p>
          {info?.features?.includes(FeatureAgentConfig) ? (
            <div className="field">
              <label className="row">
                <input
                  type="checkbox"
                  checked={form.agentConfig}
                  onChange={(e) => change("agentConfig", e.target.checked)}
                  data-testid="defaults-agent-config"
                />
                Give the sandboxes a copy of my agent configuration
              </label>
              <p className="help">
                Each sandbox gets a read-only copy of your instructions, skills and commands for its agent, for example ~/.claude/CLAUDE.md. It
                never gets your logins, settings, hooks or MCP servers. A sandbox reads the files again at each start.
              </p>
            </div>
          ) : null}
          {check.problem ? (
            <p className="settings-problem" role="alert">
              {check.problem}
            </p>
          ) : null}
          <ErrorNote error={error} title="Cannot save the defaults" />
          {note ? (
            <p className="settings-saved" role="status" data-testid="defaults-note">
              {note}
            </p>
          ) : null}
          <div className="row settings-buttons">
            <button type="submit" className="btn primary" disabled={!check.update || check.problem !== "" || saving}>
              {saving ? "Saving…" : "Save"}
            </button>
            <button type="button" className="btn" onClick={() => setForm(defaultsForm(settings))} disabled={!check.update || saving}>
              Undo the changes
            </button>
          </div>
          <p className="help">
            The daemon keeps the defaults in{" "}
            <span className="mono">
              <Untrusted value={settings.file} max={Limits.path} />
            </span>
            .
          </p>
        </form>
      ) : !loadError ? (
        <p className="muted">Loading the settings…</p>
      ) : null}
    </section>
  );
}

registerSection({ id: "defaults", title: "Defaults", order: 20, component: DefaultsSection });
