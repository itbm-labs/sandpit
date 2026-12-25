// The actions on a conversation that the list and the page of a
// conversation both have: export, remove, and continue in a sandbox.

import { useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import type { MenuItem } from "../../components/Menu.tsx";
import { attempt } from "../../lib/call.ts";
import { copyText } from "../../lib/copy.ts";
import { type api, HistoryService } from "../../lib/services.ts";
import { showError, showToast } from "../../lib/toasts.ts";
import { ContinueDialog } from "./ContinueDialog.tsx";
import { titleOf } from "./model.ts";

/** copyConversation puts a conversation into the clipboard, as Markdown. */
export async function copyConversation(e: api.HistoryEntry): Promise<void> {
  const r = await attempt(HistoryService.Markdown(e.id));
  if (r.error) {
    showError("Cannot copy the conversation", r.error);
  } else if (copyText(r.value ?? "")) {
    showToast({ kind: "ok", title: "The conversation is in the clipboard.", message: "It can have secrets. Read it before you share it." });
  } else {
    showToast({ kind: "error", title: "Cannot copy the conversation", message: "The app cannot write to the clipboard." });
  }
}

async function exportConversation(e: api.HistoryEntry, format: "markdown" | "files"): Promise<void> {
  const r = await attempt(HistoryService.Export(e.id, format));
  if (r.error) {
    showError("Cannot export the conversation", r.error);
  } else if (r.value) {
    showToast({ kind: "ok", title: "The conversation is in a file.", message: `${r.value}. It can have secrets. Read it before you share it.` });
  }
}

/** exportItems returns the menu of the export. */
export function exportItems(e: api.HistoryEntry): MenuItem[] {
  return [
    {
      label: "Export as Markdown…",
      onSelect: () => void exportConversation(e, "markdown"),
      disabled: !e.transcript,
      title: e.transcript ? undefined : "Sandpit cannot read the conversations of this agent. Export the files.",
    },
    { label: "Export the files of the agent…", onSelect: () => void exportConversation(e, "files") },
  ];
}

export interface HistoryActions {
  /** goOn opens the dialog that continues a conversation in a sandbox. */
  goOn: (e: api.HistoryEntry) => void;
  /** remove asks, and then removes conversations. */
  remove: (list: readonly api.HistoryEntry[]) => void;
  /** dialogs are the dialogs of the actions. The screen must render them. */
  dialogs: React.ReactNode;
}

/** useHistoryActions returns the actions with a dialog. onRemoved runs after a remove, also after a part of it failed. */
export function useHistoryActions(sandboxes: readonly api.Sandbox[], onRemoved: (ids: readonly string[], ok: boolean) => void): HistoryActions {
  const [going, setGoing] = useState<api.HistoryEntry | null>(null);
  const [removing, setRemoving] = useState<readonly api.HistoryEntry[]>([]);
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    const ids = removing.map((e) => e.id);
    setBusy(true);
    const r = await attempt(HistoryService.Remove(ids));
    setBusy(false);
    setRemoving([]);
    if (r.error) {
      showError(ids.length === 1 ? "Cannot delete the conversation" : "Cannot delete all conversations", r.error);
    }
    onRemoved(ids, !r.error);
  };
  const again = removing.some((e) => sandboxes.some((sb) => sb.id === e.sandbox_id));
  const dialogs = (
    <>
      {going ? <ContinueDialog entry={going} sandboxes={sandboxes} onClose={() => setGoing(null)} /> : null}
      {removing.length > 0 ? (
        <ConfirmDialog
          title={removing.length === 1 ? "Delete the conversation?" : `Delete ${removing.length} conversations?`}
          confirmLabel="Delete"
          danger
          busy={busy}
          onConfirm={() => void remove()}
          onCancel={() => setRemoving([])}
        >
          {removing.length === 1 ? <p className="wrap-any">{titleOf(removing[0], 200)}</p> : null}
          <p>Sandpit removes the copy on this computer. You cannot get it back.</p>
          {again ? (
            <p className="muted">
              {removing.length === 1 ? "The sandbox of the conversation exists" : "The sandbox of one or more of them exists"}. Its next stop copies the conversation again.
            </p>
          ) : null}
        </ConfirmDialog>
      ) : null}
    </>
  );
  return { goOn: setGoing, remove: setRemoving, dialogs };
}
