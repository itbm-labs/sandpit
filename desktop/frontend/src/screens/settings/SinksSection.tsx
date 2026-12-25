// The Event sinks part of the Settings screen: the sinks of the daemon
// settings and of the organisation policy, with their state and their
// counters. The app cannot add or change a sink: the setting event_sinks
// does that. The app can set and remove the credential headers of an otlp
// or http sink.
//
// A header value stays in its password field until the user saves. Then
// the part reads each value, clears the field at once, and sends the
// values to SystemService.SetSinkCredential. No value goes into React
// state, and no call returns a value. All text from the daemon shows
// through <Untrusted>.

import { type FormEvent, useCallback, useEffect, useId, useRef, useState } from "react";
import { Ago } from "../../components/Ago.tsx";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { type api, type SinkHeader, SystemService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import {
  counterText,
  MaxSinkHeaders,
  MaxSinkHeaderTotal,
  sinkNamesProblem,
  SinkStateText,
  sinkTakesCredential,
  sinkValueProblem,
  stateText,
} from "./model.ts";
import { registerSection } from "./sections.ts";

interface HeaderRow {
  id: number;
  name: string;
}

function CredentialForm({ sink, onClose, onSaved }: { sink: api.EventSink; onClose: () => void; onSaved: () => void }) {
  const ids = useId();
  const nextRow = useRef(2);
  const [rows, setRows] = useState<HeaderRow[]>([{ id: 1, name: "Authorization" }]);
  // The password fields of the values, by row ID. Their text never goes
  // into React state.
  const fields = useRef(new Map<number, HTMLInputElement>());
  const [problem, setProblem] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<AppError | null>(null);

  const clearValues = () => {
    for (const el of fields.current.values()) {
      el.value = "";
    }
  };
  // The values go when the form closes.
  useEffect(() => {
    const map = fields.current;
    return () => {
      for (const el of map.values()) {
        el.value = "";
      }
    };
  }, []);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (saving) {
      return;
    }
    setError(null);
    const names = rows.map((r) => r.name.trim());
    const p = sinkNamesProblem(names);
    if (p) {
      setProblem(p);
      return;
    }
    // Read each value and clear its field before the call starts.
    const headers: SinkHeader[] = rows.map((r) => {
      const el = fields.current.get(r.id);
      const value = el?.value ?? "";
      if (el) {
        el.value = "";
      }
      return { name: r.name.trim(), value };
    });
    let total = 0;
    for (const h of headers) {
      const vp = sinkValueProblem(h.name, h.value);
      if (vp) {
        setProblem(`${vp} Type the values again.`);
        return;
      }
      total += h.name.length + h.value.length;
    }
    if (total > MaxSinkHeaderTotal) {
      setProblem(`The headers have more than ${MaxSinkHeaderTotal / 1024} KiB. Type the values again.`);
      return;
    }
    setProblem("");
    setSaving(true);
    const r = await attempt(SystemService.SetSinkCredential(sink.name, headers));
    setSaving(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    onSaved();
  };

  return (
    <form className="settings-form sink-credential" onSubmit={(e) => void submit(e)} aria-labelledby={`${ids}-title`} data-testid="sink-credential">
      <h3 id={`${ids}-title`}>
        Credential of the sink <Untrusted value={sink.name} max={64} className="mono" />
      </h3>
      <p className="muted">
        The sink sends these headers with each request. The daemon keeps the values in its secret store. The app never shows a value, and a new
        credential replaces all headers of the old credential.
      </p>
      {rows.map((row, i) => (
        <div className="sink-header-row" key={row.id} data-testid="sink-header-row">
          <div className="field">
            <label htmlFor={`${ids}-name-${row.id}`}>{`Header ${i + 1}`}</label>
            <input
              id={`${ids}-name-${row.id}`}
              className="input mono"
              value={row.name}
              onChange={(e) => setRows((rs) => rs.map((x) => (x.id === row.id ? { ...x, name: e.target.value } : x)))}
              placeholder="Authorization"
              autoComplete="off"
              spellCheck={false}
              maxLength={64}
              data-testid="sink-header-name"
            />
          </div>
          <div className="field grow">
            <label htmlFor={`${ids}-value-${row.id}`}>{`Value of header ${i + 1}`}</label>
            <input
              id={`${ids}-value-${row.id}`}
              ref={(el) => {
                if (el) {
                  fields.current.set(row.id, el);
                } else {
                  fields.current.delete(row.id);
                }
              }}
              className="input mono"
              type="password"
              placeholder="Bearer …"
              autoComplete="off"
              autoCorrect="off"
              autoCapitalize="off"
              spellCheck={false}
              data-testid="sink-header-value"
            />
          </div>
          <button
            type="button"
            className="btn small"
            disabled={rows.length === 1 || saving}
            onClick={() => setRows((rs) => rs.filter((x) => x.id !== row.id))}
            aria-label={`Remove header ${i + 1}`}
          >
            Remove
          </button>
        </div>
      ))}
      <div className="toolbar settings-buttons">
        <button
          type="button"
          className="btn"
          disabled={rows.length >= MaxSinkHeaders || saving}
          onClick={() => {
            const id = nextRow.current++;
            setRows((rs) => [...rs, { id, name: "" }]);
          }}
          data-testid="sink-header-add"
        >
          Add a header
        </button>
        <button type="submit" className="btn primary" disabled={saving} data-testid="sink-credential-save">
          {saving ? "Saving…" : "Save the credential"}
        </button>
        <button
          type="button"
          className="btn"
          onClick={() => {
            clearValues();
            onClose();
          }}
        >
          Cancel
        </button>
      </div>
      {problem ? (
        <p className="settings-problem" role="alert" data-testid="sink-credential-problem">
          {problem}
        </p>
      ) : null}
      <ErrorNote error={error} title="Cannot save the credential" onDismiss={() => setError(null)} />
    </form>
  );
}

function SinkRow({
  sink,
  disabled,
  onCredential,
  onRemove,
}: {
  sink: api.EventSink;
  disabled: boolean;
  onCredential: () => void;
  onRemove: () => void;
}) {
  const st = stateText(SinkStateText, sink.state);
  const help = SinkStateText[String(sink.state ?? "")]?.help;
  const detail = [sink.protocol, sink.format].filter((x) => typeof x === "string" && x !== "").join(" · ");
  const name = cleanText(sink.name, 64);
  return (
    <tr data-testid="sink-row" data-name={name} data-state={cleanText(sink.state, 32)}>
      <td>
        <span className={`mono ${name.length > 20 ? "sink-name" : "nowrap"}`}>
          <Untrusted value={sink.name} max={64} />
        </span>
        {sink.locked ? (
          <div>
            <span className="badge info" title="The organisation policy adds this sink. You cannot change or remove it." data-testid="sink-org">
              Organisation
            </span>
          </div>
        ) : null}
      </td>
      <td>
        <span className="nowrap">
          <Untrusted value={sink.type} max={32} />
        </span>
        {detail ? (
          <div className="muted sink-detail">
            <Untrusted value={detail} max={Limits.short} />
          </div>
        ) : null}
      </td>
      <td>
        <span className={`badge ${st.badge}`} title={help} data-testid="sink-state">
          <Untrusted value={st.label} max={32} />
        </span>
        {sink.last_error ? (
          <div className="muted" data-testid="sink-error">
            <span className="cell-wrap sink-error" title={cleanText(sink.last_error, Limits.message)}>
              <Untrusted value={sink.last_error} max={Limits.message} />
            </span>
          </div>
        ) : null}
      </td>
      <td data-testid="sink-counters">
        <span className="nowrap">{`${counterText(sink.delivered)} sent`}</span>
        <div className="muted">
          <span className="nowrap">{`${counterText(sink.failed)} failed ·`}</span> <span className="nowrap">{`${counterText(sink.dropped)} dropped ·`}</span>{" "}
          <span className="nowrap">{`${counterText(sink.queued)} queued`}</span>
        </div>
      </td>
      <td>
        <Ago value={sink.last_success} empty="Never" />
      </td>
      <td className="actions-cell">
        {sinkTakesCredential(sink) ? (
          <div className="actions">
            <button type="button" className="btn small" disabled={disabled} onClick={onCredential} aria-label={`Set the credential of ${name}`}>
              Set
            </button>
            <button type="button" className="btn small danger" disabled={disabled} onClick={onRemove} aria-label={`Remove the credential of ${name}`}>
              Remove
            </button>
          </div>
        ) : (
          <div className="actions muted nowrap">No credential</div>
        )}
      </td>
    </tr>
  );
}

export function SinksSection() {
  const ids = useId();
  const daemon = useDaemon();
  const [sinks, setSinks] = useState<api.EventSink[] | null>(null);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [editing, setEditing] = useState<api.EventSink | null>(null);
  const [removing, setRemoving] = useState<api.EventSink | null>(null);
  const [failure, setFailure] = useState<AppError | null>(null);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const r = await attempt(SystemService.Sinks());
    if (!live.current) {
      return;
    }
    setSinks(r.value ?? null);
    setLoadError(r.error ?? null);
  }, []);

  useEffect(() => {
    void load();
  }, [load, daemon.connected]);

  const remove = async (s: api.EventSink) => {
    setRemoving(null);
    setBusy(true);
    setFailure(null);
    setNote("");
    const r = await attempt(SystemService.RemoveSinkCredential(s.name));
    if (!live.current) {
      return;
    }
    setBusy(false);
    if (r.error) {
      setFailure(r.error);
      return;
    }
    setNote(`Removed the credential of the sink ${cleanText(s.name, 64)}.`);
    void load();
  };

  const list = sinks ?? [];
  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-sinks">
      <h2 id={`${ids}-title`}>Event sinks</h2>
      <p className="muted">
        An event sink gets a copy of the daemon events, for example a file, a syslog server or a SIEM. The setting event_sinks gives your sinks, and
        an organisation policy can add more. The app shows the sinks and can set the credential headers of an otlp or http sink.
      </p>
      <div className="toolbar settings-buttons">
        <button type="button" className="btn small" onClick={() => void load()} data-testid="sinks-refresh">
          Refresh
        </button>
      </div>
      <ErrorNote error={loadError} title="Cannot list the event sinks" />
      <ErrorNote error={failure} title="Cannot remove the credential" onDismiss={() => setFailure(null)} />
      {note ? (
        <p className="settings-saved" role="status" data-testid="sinks-note">
          <Untrusted value={note} max={Limits.message} />
        </p>
      ) : null}
      {!loadError ? (
        <div className="table-wrap">
          <table className="table" data-mid="5" data-testid="sinks-table">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Type</th>
                <th scope="col">State</th>
                <th scope="col">Events</th>
                <th scope="col">Last delivery</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Credential</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.map((s) => (
                <SinkRow
                  key={s.name}
                  sink={s}
                  disabled={busy || (daemon.known && !daemon.connected)}
                  onCredential={() => {
                    setNote("");
                    setEditing(s);
                  }}
                  onRemove={() => setRemoving(s)}
                />
              ))}
              {list.length === 0 ? (
                <tr>
                  <td colSpan={6} className="empty" data-testid="sinks-empty">
                    {sinks ? "The daemon has no event sinks. Add a sink to the setting event_sinks of the daemon." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      ) : null}
      <p className="muted settings-table-note">
        The daemon does not tell which headers a credential has. A failing sink with HTTP status 401 or 403 in its error needs a new credential.
      </p>
      {editing ? (
        <CredentialForm
          key={editing.name}
          sink={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setNote(`Saved the credential of the sink ${cleanText(editing.name, 64)}. The sink uses it at its next send.`);
            setEditing(null);
            void load();
          }}
        />
      ) : null}
      {removing ? (
        <ConfirmDialog
          title="Remove the credential?"
          confirmLabel="Remove"
          danger
          onConfirm={() => void remove(removing)}
          onCancel={() => setRemoving(null)}
        >
          <p>
            The sink <strong><Untrusted value={removing.name} max={64} /></strong> then sends no credential headers. The collector can refuse the
            events.
          </p>
        </ConfirmDialog>
      ) : null}
    </section>
  );
}

registerSection({ id: "sinks", title: "Event sinks", order: 55, component: SinksSection });
