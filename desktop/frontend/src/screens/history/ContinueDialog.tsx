// The dialog "Continue in a sandbox". A new sandbox gets the folder and the
// agent of the conversation, as "sandpit run --continue" does. A sandbox
// that exists gets a copy, as "sandpit history restore" does, when it does
// not have the conversation. Its terminal then opens the conversation
// (lib/continue.ts).

import { useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { jobPath } from "../../components/JobWatch.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { continueNext } from "../../lib/continue.ts";
import type { AppError } from "../../lib/errors.ts";
import { putJob } from "../../lib/jobs.ts";
import { navigate, pathFor } from "../../lib/router.ts";
import { type api, HistoryService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { showToast } from "../../lib/toasts.ts";
import { canStartNew, targetsOf, titleOf } from "./model.ts";

export interface ContinueDialogProps {
  entry: api.HistoryEntry;
  sandboxes: readonly api.Sandbox[];
  onClose: () => void;
}

/** resumeHint tells how the user opens a copied conversation in an agent. */
const resumeHint = "To open it, use the command of the agent for an earlier conversation, for example /resume.";

export function ContinueDialog({ entry: e, sandboxes, onClose }: ContinueDialogProps) {
  const targets = targetsOf(e, sandboxes);
  const fresh = canStartNew(e);
  // A second sandbox for the same agent and folder needs a name.
  const twin = targets.find((sb) => sb.workspace === e.workspace && String(sb.mode) === "direct");
  const [where, setWhere] = useState<"new" | "old">(fresh && !twin ? "new" : targets.length > 0 ? "old" : "new");
  const [target, setTarget] = useState(targets[0]?.id ?? "");
  const [name, setName] = useState("");
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const nameProblem = twin && name.trim() === "" ? `The sandbox ${cleanText(twin.name, 64)} has the same agent and folder. Give the new one a name.` : "";
  const possible = where === "new" ? fresh : target !== "";
  const chosen = targets.find((sb) => sb.id === target);

  const go = async () => {
    setTried(true);
    if (!possible || (where === "new" && nameProblem)) {
      return;
    }
    setBusy(true);
    setError(null);
    if (where === "new") {
      const r = await attempt(HistoryService.ContinueInNew(e.id, name.trim()));
      const job = putJob(r.value);
      setBusy(false);
      if (!job) {
        setError(r.error ?? null);
        return;
      }
      onClose();
      navigate(jobPath(job));
      return;
    }
    const r = await attempt(HistoryService.ContinueIn(e.id, target));
    setBusy(false);
    if (r.error || !r.value) {
      setError(r.error ?? null);
      return;
    }
    const sandbox = r.value.sandbox;
    if (r.value.opens) {
      continueNext(sandbox);
    } else {
      const box = cleanText(chosen?.name, 64);
      showToast({ kind: "info", title: r.value.had ? `The sandbox ${box} has this conversation already.` : `The conversation is in the sandbox ${box}.`, message: resumeHint });
    }
    onClose();
    navigate(pathFor("/sandboxes/:id/:tab", { id: sandbox, tab: "terminal" }));
  };

  return (
    <Modal
      title="Continue in a sandbox"
      onClose={onClose}
      testId="continue-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="button" className="btn primary" onClick={() => void go()} disabled={busy || !possible} data-testid="continue-go">
            {busy ? "Copying…" : "Continue"}
          </button>
        </>
      }
    >
      <form
        className="form"
        onSubmit={(ev) => {
          ev.preventDefault();
          void go();
        }}
      >
        <ErrorNote error={error} title="Cannot continue the conversation" />
        <p className="wrap-any">
          <strong>{titleOf(e, 200)}</strong>
        </p>
        <div className="history-choice" role="radiogroup" aria-label="Sandbox">
          <label className="check">
            <input type="radio" name="continue-where" checked={where === "new"} disabled={!fresh} onChange={() => setWhere("new")} />
            <span>
              A new sandbox
              <span className="muted history-about">
                {fresh ? (
                  <>
                    With the agent <Untrusted value={e.agent} max={64} /> in the folder{" "}
                    <span className="mono">
                      <Untrusted value={e.workspace} max={Limits.path} />
                    </span>
                    . The agent can change the files in the folder.
                  </>
                ) : e.can_continue ? (
                  "The conversation had no folder. Select a sandbox that exists."
                ) : (
                  "The agent cannot open this conversation at its start. Copy it to a sandbox that exists."
                )}
              </span>
            </span>
          </label>
          {where === "new" && fresh ? (
            <div className="history-more">
              <Field id="continue-name" label={twin ? "Name" : "Name (optional)"} problem={tried ? nameProblem : ""} help={twin && !tried ? nameProblem : undefined}>
                {(c) => <input {...c} className="input" value={name} maxLength={64} autoComplete="off" spellCheck={false} onChange={(ev) => setName(ev.target.value)} />}
              </Field>
            </div>
          ) : null}
          <label className="check">
            <input type="radio" name="continue-where" checked={where === "old"} disabled={targets.length === 0} onChange={() => setWhere("old")} />
            <span>
              A sandbox that exists
              <span className="muted history-about">
                {targets.length > 0
                  ? "The sandbox keeps its own conversations. Sandpit starts it when it is stopped."
                  : `No sandbox can take it. The sandbox must have the agent ${cleanText(e.agent, 64)}, and it must have no kits.`}
              </span>
            </span>
          </label>
          {where === "old" && targets.length > 0 ? (
            <div className="history-more">
              <Field
                id="continue-sandbox"
                label="Sandbox"
                help={chosen && (String(chosen.state) === "running" || !e.can_continue) ? `The agent does not open the conversation itself. ${resumeHint}` : undefined}
              >
                {(c) => (
                  <select {...c} className="input" value={target} onChange={(ev) => setTarget(ev.target.value)}>
                    {targets.map((sb) => (
                      <option key={sb.id} value={sb.id}>
                        {cleanText(sb.name, 64)} ({String(sb.state) === "running" ? "running" : "stopped"})
                      </option>
                    ))}
                  </select>
                )}
              </Field>
            </div>
          ) : null}
        </div>
        <button type="submit" hidden />
      </form>
    </Modal>
  );
}
