// The Doctor part of the Settings screen: the checks of "sandpit doctor".
// The checks also run when the daemon does not run. Their texts come from
// the CLI: the part shows them only as text.

import { useCallback, useEffect, useId, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { type doctor, SystemService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { doctorBadge, DoctorStatusText, doctorSummary } from "./model.ts";
import { registerSection } from "./sections.ts";

export function DoctorSection() {
  const ids = useId();
  const [checks, setChecks] = useState<doctor.Check[] | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [running, setRunning] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const run = useCallback(async () => {
    setRunning(true);
    setError(null);
    const r = await attempt(SystemService.Doctor());
    if (!live.current) {
      return;
    }
    setRunning(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    setChecks(r.value ?? []);
  }, []);

  useEffect(() => {
    void run();
  }, [run]);

  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-doctor">
      <h2 id={`${ids}-title`}>Doctor</h2>
      <p className="muted">The doctor checks this computer for the parts that Sandpit needs.</p>
      <div className="row settings-buttons">
        <button type="button" className="btn" onClick={() => void run()} disabled={running}>
          {running ? "Checking…" : "Check again"}
        </button>
        {checks && !running ? (
          <span className="muted" data-testid="doctor-summary">
            {doctorSummary(checks)}
          </span>
        ) : null}
      </div>
      <ErrorNote error={error} title="Cannot run the doctor" />
      {checks ? (
        <div className="table-wrap">
          <table className="table" data-testid="doctor-table">
            <thead>
              <tr>
                <th scope="col">Check</th>
                <th scope="col">State</th>
                <th scope="col">Result</th>
              </tr>
            </thead>
            <tbody>
              {checks.map((c, i) => (
                <tr key={i} data-testid="doctor-row" data-status={doctorBadge(c.status)}>
                  <td className="nowrap">
                    <Untrusted value={c.name} max={64} />
                  </td>
                  <td>
                    <span className={`badge ${doctorBadge(c.status)}`}>{DoctorStatusText[c.status] ?? DoctorStatusText.warn}</span>
                  </td>
                  <td>
                    <Untrusted value={c.message} max={Limits.message} />
                    {c.hint ? (
                      <p className="help settings-hint">
                        <Untrusted value={c.hint} max={Limits.message} />
                      </p>
                    ) : null}
                    {c.keys && c.keys.length > 0 ? (
                      <ul className="settings-keys" data-testid="doctor-keys">
                        {c.keys.map((k, j) => (
                          <li key={j} className="mono">
                            <Untrusted value={k.type} max={32} /> <Untrusted value={k.fingerprint} max={128} />{" "}
                            <span className="muted">
                              <Untrusted value={k.comment} max={128} />
                            </span>
                          </li>
                        ))}
                      </ul>
                    ) : null}
                  </td>
                </tr>
              ))}
              {checks.length === 0 ? (
                <tr>
                  <td colSpan={3} className="empty">
                    The doctor gave no checks.
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      ) : running ? (
        <p className="muted">Running the checks…</p>
      ) : null}
    </section>
  );
}

registerSection({ id: "doctor", title: "Doctor", order: 60, component: DoctorSection });
