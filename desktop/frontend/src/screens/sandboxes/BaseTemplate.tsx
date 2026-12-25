// The choice of the base template in the "New sandbox" dialog. An older
// daemon does not know the short names, so the choice is not there.

import { FeatureBaseTemplates, useFeature } from "../../lib/features.ts";
import { BaseTemplates } from "./model.ts";

export interface BaseTemplateProps {
  /** value is the short name of a base template, or "" for the settings. */
  value: string;
  onChange: (value: string) => void;
}

export function BaseTemplate({ value, onChange }: BaseTemplateProps) {
  if (!useFeature(FeatureBaseTemplates)) {
    return null;
  }
  const help = BaseTemplates.find((b) => b.name === value)?.help ?? "The base template sets the programs of the sandbox. The sandbox keeps its base template.";
  return (
    <div className="field">
      <label htmlFor="ns-base">Base template</label>
      <select id="ns-base" className="input" value={value} onChange={(e) => onChange(e.target.value)} aria-describedby="ns-base-help">
        <option value="">Default (from the settings)</option>
        {BaseTemplates.map((b) => (
          <option key={b.name} value={b.name}>
            {b.label}
          </option>
        ))}
      </select>
      <span className="help" id="ns-base-help">
        {help}
      </span>
    </div>
  );
}
