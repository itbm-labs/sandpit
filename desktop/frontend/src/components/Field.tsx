// <Field> is a field of a form: the label, the control, and under it the
// problem, the warning and the help. A screen reader reads these texts with
// the control.

import type { ReactNode } from "react";

/** ControlProps are the attributes that the control must have. */
export interface ControlProps {
  id: string;
  "aria-describedby"?: string;
  "aria-invalid"?: true;
}

export interface FieldProps {
  /** id is the id of the control, and the value of data-field of the whole field. */
  id: string;
  label: string;
  /** problem tells what is wrong with the value. The user must correct it. */
  problem?: string;
  /** warning is a note on the value, which does not stop the user. */
  warning?: ReactNode;
  help?: ReactNode;
  children: (control: ControlProps) => ReactNode;
}

export function Field({ id, label, problem, warning, help, children }: FieldProps) {
  const described = [problem ? `${id}-problem` : "", warning ? `${id}-warning` : "", help ? `${id}-help` : ""].filter(Boolean).join(" ");
  return (
    <div className="field" data-field={id}>
      <label htmlFor={id}>{label}</label>
      {children({ id, "aria-describedby": described || undefined, "aria-invalid": problem ? true : undefined })}
      {problem ? (
        <p className="field-error" id={`${id}-problem`}>
          {problem}
        </p>
      ) : null}
      {warning ? (
        <div className="field-warn" id={`${id}-warning`} role="status">
          {warning}
        </div>
      ) : null}
      {help ? (
        <span className="help" id={`${id}-help`}>
          {help}
        </span>
      ) : null}
    </div>
  );
}
