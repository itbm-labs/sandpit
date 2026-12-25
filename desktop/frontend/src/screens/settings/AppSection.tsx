// The App part of the Settings screen: the preferences of the desktop app.
// The editor is one of a fixed list of editors, or the program file of one
// of them. With editor_remote, the editors with SSH open the sandbox over
// SSH. The Go side checks the preferences again before it saves them. The
// colours change as soon as the user selects them: that choice has no Save
// button, and it does not save the other changes of the form.

import { type FormEvent, useCallback, useEffect, useId, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { type AppInfo, AppService, type EditorInfo, type prefs, PrefsService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { currentTheme, setTheme, type Theme, Themes, toTheme } from "../../lib/theme.ts";
import { editorProblem, UpdateChannels } from "./model.ts";
import { registerSection } from "./sections.ts";

/** pathChoice is the value of the editor choice for a program file. */
const pathChoice = "(program file)";

function same(a: prefs.Prefs, b: prefs.Prefs): boolean {
  return (
    a.update_channel === b.update_channel &&
    a.editor === b.editor &&
    a.editor_remote === b.editor_remote &&
    a.notifications === b.notifications &&
    a.start_at_login === b.start_at_login &&
    a.close_to_tray === b.close_to_tray &&
    a.start_daemon === b.start_daemon
  );
}

export function AppSection() {
  const ids = useId();
  const [saved, setSaved] = useState<prefs.Prefs | null>(null);
  const [form, setForm] = useState<prefs.Prefs | null>(null);
  const [path, setPath] = useState("");
  const [fileProblem, setFileProblem] = useState("");
  const [editors, setEditors] = useState<EditorInfo[]>([]);
  const [version, setVersion] = useState<AppInfo | null>(null);
  const [pickProblem, setPickProblem] = useState("");
  const [error, setError] = useState<AppError | null>(null);
  const [themeError, setThemeError] = useState<AppError | null>(null);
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
    const [st, eds, v] = await Promise.all([attempt(PrefsService.Get()), attempt(PrefsService.Editors()), attempt(AppService.Version())]);
    if (!live.current) {
      return;
    }
    if (st.error || !st.value) {
      setError(st.error ?? null);
      return;
    }
    setSaved(st.value.prefs);
    setForm(st.value.prefs);
    setPath(st.value.path);
    setFileProblem(st.value.problem ?? "");
    setEditors(eds.value ?? []);
    setVersion(v.value ?? null);
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const names = editors.map((e) => e.name);

  const change = (p: Partial<prefs.Prefs>) => {
    setNote("");
    setForm((f) => (f ? { ...f, ...p } : f));
  };

  const pickEditor = async () => {
    setPickProblem("");
    const r = await attempt(AppService.PickFile("Select the program of the editor"));
    if (!live.current) {
      return;
    }
    if (r.error) {
      setError(r.error);
      return;
    }
    if (!r.value) {
      return;
    }
    const problem = editorProblem(r.value, names);
    if (problem) {
      setPickProblem(problem);
      return;
    }
    change({ editor: r.value });
  };

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (!form || !saved || saving || same(form, saved)) {
      return;
    }
    setSaving(true);
    setError(null);
    const r = await attempt(PrefsService.Set(form));
    if (!live.current) {
      return;
    }
    setSaving(false);
    if (r.error || !r.value) {
      setError(r.error ?? { code: "internal", message: "The app did not save the preferences.", hint: "" });
      return;
    }
    setSaved(r.value.prefs);
    setForm(r.value.prefs);
    setPath(r.value.path);
    setFileProblem(r.value.problem ?? "");
    setNote("Saved the preferences.");
  };

  const saveTheme = async (theme: Theme) => {
    if (!saved || saving) {
      return;
    }
    const before = currentTheme();
    setTheme(theme);
    setSaving(true);
    setThemeError(null);
    const r = await attempt(PrefsService.Set({ ...saved, theme }));
    if (r.error || !r.value) {
      setTheme(before);
    }
    if (!live.current) {
      return;
    }
    setSaving(false);
    if (r.error || !r.value) {
      setThemeError(r.error ?? { code: "internal", message: "The app did not save the preferences.", hint: "" });
      return;
    }
    const prefs = r.value.prefs;
    setSaved(prefs);
    setForm((f) => (f ? { ...f, theme: prefs.theme } : prefs));
    setFileProblem(r.value.problem ?? "");
  };

  const isPath = form ? form.editor !== "" && !names.includes(form.editor) : false;
  const choice = !form ? "" : isPath ? pathChoice : form.editor;
  const changed = form && saved ? !same(form, saved) : false;

  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-app">
      <h2 id={`${ids}-title`}>App</h2>
      {version ? (
        <p className="muted" data-testid="app-version">
          Sandpit app <Untrusted value={version.version} max={64} />
          {version.commit ? (
            <>
              {" "}
              (<Untrusted value={version.commit} max={64} />)
            </>
          ) : null}{" "}
          for <Untrusted value={version.os} max={32} /> on <Untrusted value={version.arch} max={32} />.
        </p>
      ) : null}
      {fileProblem ? (
        <div className="note warn" data-testid="prefs-problem">
          <p>
            The app cannot read its preferences file, so it uses the defaults. Save the preferences to write a new file.{" "}
            <Untrusted value={fileProblem} max={Limits.message} />
          </p>
        </div>
      ) : null}
      {saved ? (
        <>
          <fieldset className="settings-choice settings-theme">
            <legend>Colours</legend>
            {Themes.map((t) => (
              <label key={t.value}>
                <input
                  type="radio"
                  name={`${ids}-theme`}
                  value={t.value}
                  checked={toTheme(saved.theme) === t.value}
                  disabled={saving}
                  onChange={() => void saveTheme(t.value)}
                  data-testid={`app-theme-${t.value}`}
                />{" "}
                {t.label}
              </label>
            ))}
          </fieldset>
          <ErrorNote error={themeError} title="Cannot save the colours" />
        </>
      ) : null}
      {form ? (
        <form className="settings-form" onSubmit={(e) => void save(e)}>
          <div className="field">
            <label htmlFor={`${ids}-editor`}>Editor for “Open in an editor”</label>
            <div className="row">
              <select
                id={`${ids}-editor`}
                className="input settings-medium"
                value={choice}
                onChange={(e) => {
                  if (e.target.value !== pathChoice) {
                    setPickProblem("");
                    change({ editor: e.target.value });
                  }
                }}
                data-testid="app-editor"
              >
                <option value="">Automatic</option>
                {editors.map((ed) => (
                  <option key={ed.name} value={ed.name}>
                    {ed.name}
                    {ed.available ? "" : " (not found)"}
                  </option>
                ))}
                {isPath ? <option value={pathChoice}>A program file</option> : null}
              </select>
              <button type="button" className="btn" onClick={() => void pickEditor()} data-testid="app-editor-pick">
                Select a program…
              </button>
            </div>
            {isPath ? (
              <p className="mono help" data-testid="app-editor-path">
                <Untrusted value={form.editor} max={Limits.path} />
              </p>
            ) : null}
            <p className="help">Automatic uses the first of {names.slice(0, -2).join(", ")} that the app finds.</p>
            {pickProblem ? (
              <p className="settings-problem" role="alert">
                {pickProblem}
              </p>
            ) : null}
            <label className="settings-check">
              <input
                type="checkbox"
                checked={form.editor_remote}
                onChange={(e) => change({ editor_remote: e.target.checked })}
                data-testid="app-editor-remote"
              />{" "}
              Open the editor in the sandbox (SSH)
            </label>
            <p className="help" data-testid="app-editor-remote-help">
              VS Code, Cursor, VS Code Insiders, VSCodium and Windsurf then open the files in the sandbox over SSH, also when the sandbox
              has no folder on the host. The editor needs its SSH extension. Windsurf has it built in. The other editors always open the
              host folder of the sandbox.
            </p>
          </div>

          <fieldset className="settings-choice">
            <legend>Updates</legend>
            {UpdateChannels.map((c) => (
              <label key={c.value}>
                <input
                  type="radio"
                  name={`${ids}-channel`}
                  value={c.value}
                  checked={form.update_channel === c.value}
                  onChange={() => change({ update_channel: c.value })}
                  data-testid={`app-channel-${c.value}`}
                />{" "}
                {c.label}: <span className="muted">{c.help}</span>
              </label>
            ))}
          </fieldset>

          <fieldset className="settings-choice">
            <legend>Behaviour</legend>
            <label>
              <input
                type="checkbox"
                checked={form.start_daemon}
                onChange={(e) => change({ start_daemon: e.target.checked })}
                data-testid="app-start-daemon"
              />{" "}
              Start the daemon when the app starts
            </label>
            <label>
              <input
                type="checkbox"
                checked={form.notifications}
                onChange={(e) => change({ notifications: e.target.checked })}
                data-testid="app-notifications"
              />{" "}
              Show notifications for approvals, alerts and agents
            </label>
            <label>
              <input
                type="checkbox"
                checked={form.start_at_login}
                onChange={(e) => change({ start_at_login: e.target.checked })}
                data-testid="app-start-at-login"
              />{" "}
              Start the app when I log in
            </label>
            <label>
              <input
                type="checkbox"
                checked={form.close_to_tray}
                onChange={(e) => change({ close_to_tray: e.target.checked })}
                data-testid="app-close-to-tray"
              />{" "}
              Keep the app in the tray when I close the window
            </label>
          </fieldset>

          <ErrorNote error={error} title="Cannot save the preferences" />
          {note ? (
            <p className="settings-saved" role="status" data-testid="app-note">
              {note}
            </p>
          ) : null}
          <div className="row settings-buttons">
            <button type="submit" className="btn primary" disabled={!changed || saving}>
              {saving ? "Saving…" : "Save"}
            </button>
            <button
              type="button"
              className="btn"
              onClick={() => {
                setForm(saved);
                setPickProblem("");
              }}
              disabled={!changed || saving}
            >
              Undo the changes
            </button>
          </div>
          {path ? (
            <p className="help">
              The app keeps its preferences in{" "}
              <span className="mono">
                <Untrusted value={path} max={Limits.path} />
              </span>
              .
            </p>
          ) : null}
        </form>
      ) : error ? (
        <ErrorNote error={error} title="Cannot read the preferences" />
      ) : (
        <p className="muted">Loading the preferences…</p>
      )}
    </section>
  );
}

registerSection({ id: "app", title: "App", order: 40, component: AppSection });
