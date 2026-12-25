// <FolderField> is the field for the workspace folder of a new sandbox, with
// a button that opens the folder dialog of the computer and a list of the
// last folders. It looks at the folder and tells what does not fit the mode.

import { Field } from "../../components/Field.tsx";
import { Menu } from "../../components/Menu.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, useCall } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { AppService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import type { Facts } from "./create.ts";
import { folderNote, useFolder } from "./folder.ts";

/** maxRecent is the most folders in the list. */
const maxRecent = 10;

export interface FolderFieldProps {
  id: string;
  value: string;
  onChange: (folder: string) => void;
  /** onError gets the error of the folder dialog. */
  onError: (err: AppError) => void;
  mode: string;
  /** worktree tells that the sandbox gets a new Git worktree of the folder. */
  worktree?: boolean;
  problem?: string;
  facts: Facts;
}

export function FolderField({ id, value, onChange, onError, mode, worktree = false, problem, facts }: FolderFieldProps) {
  const folder = useFolder(value, facts);
  const note = folderNote(folder, mode, worktree);
  const { data: recent } = useCall(() => AppService.RecentFolders(), []);
  const folders = (recent ?? []).slice(0, maxRecent);
  const pick = async () => {
    const r = await attempt(AppService.PickFolder("Select the workspace folder"));
    if (r.error) {
      onError(r.error);
    } else if (r.value) {
      onChange(r.value);
    }
  };
  return (
    <Field
      id={id}
      label="Workspace folder"
      problem={problem}
      warning={
        note ? (
          <>
            {note.text}
            {note.useRepo && folder?.repo ? (
              <>
                {" "}
                <button type="button" className="link-btn" onClick={() => onChange(folder.repo ?? "")}>
                  Use <Untrusted value={folder.repo} max={Limits.path} />
                </button>
              </>
            ) : null}
          </>
        ) : undefined
      }
      help={facts.remote ? "A folder on the computer of the daemon." : undefined}
    >
      {(control) => (
        <div className="row">
          <input
            {...control}
            className="input grow mono"
            value={value}
            onChange={(e) => onChange(e.target.value)}
            placeholder={facts.remote ? "/srv/project" : "~/src/project"}
            autoComplete="off"
            autoCapitalize="off"
            spellCheck={false}
          />
          <Menu
            large
            label="Recent"
            ariaLabel="Recent folders"
            disabled={folders.length === 0}
            items={folders.map((f) => ({ label: cleanText(f, Limits.path), onSelect: () => onChange(f) }))}
          />
          {/* The dialog of this computer cannot show the folders of another one. */}
          {facts.remote ? null : (
            <button type="button" className="btn" onClick={() => void pick()}>
              Select…
            </button>
          )}
        </div>
      )}
    </Field>
  );
}
