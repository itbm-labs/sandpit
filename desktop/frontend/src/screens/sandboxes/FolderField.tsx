// <FolderField> is the field for the workspace folder of a new sandbox,
// with a button that opens the folder dialog of the computer.

import type { AppError } from "../../lib/errors.ts";
import { attempt } from "../../lib/call.ts";
import { AppService } from "../../lib/services.ts";

export interface FolderFieldProps {
  id: string;
  value: string;
  onChange: (folder: string) => void;
  /** onError gets the error of the folder dialog. */
  onError: (err: AppError) => void;
}

export function FolderField({ id, value, onChange, onError }: FolderFieldProps) {
  const pick = async () => {
    const r = await attempt(AppService.PickFolder("Select the workspace folder"));
    if (r.error) {
      onError(r.error);
    } else if (r.value) {
      onChange(r.value);
    }
  };
  return (
    <div className="field">
      <label htmlFor={id}>Workspace folder</label>
      <div className="row">
        <input
          id={id}
          className="input grow mono"
          value={value}
          onChange={(e) => onChange(e.target.value)}
          placeholder="/home/you/src/project"
          autoComplete="off"
          spellCheck={false}
        />
        <button type="button" className="btn" onClick={() => void pick()}>
          Select…
        </button>
      </div>
    </div>
  );
}
