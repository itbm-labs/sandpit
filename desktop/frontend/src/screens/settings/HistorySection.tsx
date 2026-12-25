// The History part of the Settings screen: the keys history.keep,
// history.max_size and history.max_age of settings.yaml.

import { type FormEvent, useEffect, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { href } from "../../lib/router.ts";
import type { api } from "../../lib/services.ts";
import { daysText, daysValue, isFixed, sizeValue, useSettingKeys } from "./keys.ts";
import { registerSection } from "./sections.ts";

interface HistoryForm {
  keep: boolean;
  size: string;
  days: string;
}

export function HistorySection() {
  const ids = useId();
  const keys = useSettingKeys();
  const keep = keys.find("history.keep");
  const size = keys.find("history.max_size");
  const age = keys.find("history.max_age");
  const [form, setForm] = useState<HistoryForm | null>(null);
  const [saved, setSaved] = useState(false);
  const { list } = keys;
  useEffect(() => {
    if (list) {
      const text = (key: string) => list.find((s) => s.key === key)?.text ?? "";
      setForm({ keep: text("history.keep") !== "false", size: text("history.max_size"), days: daysText(text("history.max_age")) });
    }
  }, [list]);

  const title = <h2 id={`${ids}-title`}>History</h2>;
  if (keys.offline) {
    return (
      <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-history">
        {title}
        <p className="note warn">The daemon does not run. Start it in the Daemon part to change the history.</p>
      </section>
    );
  }
  const set: api.SettingValue[] = [];
  let sizeProblem = "";
  let daysProblem = "";
  if (form && keep && form.keep !== (keep.text !== "false")) {
    set.push({ key: keep.key, values: [String(form.keep)] });
  }
  if (form && size && form.size !== size.text) {
    const v = sizeValue(form.size);
    if (v === null) {
      sizeProblem = "Write a size, for example 500MiB or 2GiB.";
    } else {
      set.push({ key: size.key, values: [v] });
    }
  }
  if (form && age && form.days !== daysText(age.text)) {
    const v = daysValue(form.days);
    if (v === null) {
      daysProblem = "Write a number of days, for example 30.";
    } else {
      set.push({ key: age.key, values: [v] });
    }
  }
  const ready = set.length > 0 && !sizeProblem && !daysProblem && !keys.saving;
  const change = (c: Partial<HistoryForm>) => {
    setSaved(false);
    setForm((f) => (f ? { ...f, ...c } : f));
  };
  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (ready) {
      setSaved(await keys.save(set));
    }
  };
  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-history">
      {title}
      <p className="muted">
        Sandpit copies the conversations of the agents to this computer before a sandbox stops. You find them in <a href={href("/history")}>History</a>.
      </p>
      <p className="note warn">Conversations can have secrets. Only your user can read the files, but they are not encrypted.</p>
      <ErrorNote error={keys.loadError} title="Cannot read the settings" />
      {form && keep ? (
        <form className="settings-form" onSubmit={(e) => void save(e)}>
          <div className="field">
            <label className="check">
              <input type="checkbox" checked={form.keep} disabled={isFixed(keep)} onChange={(e) => change({ keep: e.target.checked })} data-testid="history-keep" />
              Keep the conversations when a sandbox stops
            </label>
            <span className="help">
              {isFixed(keep) ? "Your organisation sets this value." : "When you turn this off, the conversations in the history stay until you delete them."}
            </span>
          </div>
          {size ? (
            <Field id={`${ids}-size`} label="Largest size of the history" problem={sizeProblem} help="For example 500MiB or 2GiB. The oldest conversations go first. 0 means no limit.">
              {(c) => <input {...c} className="input settings-short" value={form.size} maxLength={24} disabled={isFixed(size)} onChange={(e) => change({ size: e.target.value })} data-testid="history-size" />}
            </Field>
          ) : null}
          {age ? (
            <Field id={`${ids}-days`} label="Days to keep a conversation" problem={daysProblem} help="Sandpit counts from the last change of the conversation. 0 means no limit.">
              {(c) => (
                <input {...c} className="input settings-short" inputMode="decimal" value={form.days} maxLength={24} disabled={isFixed(age)} onChange={(e) => change({ days: e.target.value })} data-testid="history-days" />
              )}
            </Field>
          ) : null}
          <p className="help">A lower limit removes the conversations over it within an hour.</p>
          <ErrorNote error={keys.error} title="Cannot save the settings" />
          {saved ? (
            <p className="settings-saved" role="status">
              Saved. The change applies now.
            </p>
          ) : null}
          <div className="row settings-buttons">
            <button type="submit" className="btn primary" disabled={!ready} data-testid="history-save">
              {keys.saving ? "Saving…" : "Save"}
            </button>
          </div>
        </form>
      ) : !keys.loadError ? (
        <p className="muted">{list ? "This version of the daemon keeps no history. Update the daemon." : "Loading the settings…"}</p>
      ) : null}
    </section>
  );
}

registerSection({ id: "history", title: "History", order: 27, component: HistorySection });
