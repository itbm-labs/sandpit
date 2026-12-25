// <AgentPicker> selects the agent of a new sandbox. Each agent is a radio
// button on a card, so the arrow keys work. A badge tells if the agent is
// ready, or needs a first download or build.

import { useEffect, useId } from "react";
import { useCall } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import { onJobEnd } from "../../lib/jobs.ts";
import { type AgentTemplates, TemplateService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { agentReadiness, Agents } from "./model.ts";
import "./sandboxes.css";

/**
 * useAgentTemplates loads which agents are ready, and loads it again after
 * a job that can make a template. It is null until the first answer, and
 * when the call fails: the picker then shows no badges.
 */
export function useAgentTemplates(): AgentTemplates | null {
  const daemon = useDaemon();
  const { data, reload } = useCall(() => TemplateService.Agents(), [daemon.connected]);
  useEffect(() => onJobEnd(() => reload()), [reload]);
  return data ?? null;
}

export interface AgentPickerProps {
  value: string;
  onChange: (agent: string) => void;
  templates: AgentTemplates | null;
  /** autoFocus marks the selected agent as the first field of a dialog. */
  autoFocus?: boolean;
}

export function AgentPicker({ value, onChange, templates, autoFocus }: AgentPickerProps) {
  const id = useId();
  const help = agentReadiness(templates, value)?.help ?? "";
  return (
    <fieldset className="agents" data-testid="agent-picker" aria-describedby={help ? `${id}-help` : undefined}>
      <legend>Agent</legend>
      <div className="agent-cards">
        {Agents.map((a) => {
          const r = agentReadiness(templates, a.name);
          const version = cleanText(templates?.agents?.find((t) => t.agent === a.name)?.version, 32);
          return (
            <label key={a.name} className="agent-card" data-testid={`agent-${a.name}`} data-state={r?.badge ?? ""}>
              <input
                type="radio"
                name={`${id}-agent`}
                value={a.name}
                checked={value === a.name}
                onChange={() => onChange(a.name)}
                data-autofocus={autoFocus && value === a.name ? true : undefined}
              />
              <span className="agent-text">
                <span className="agent-name">{a.label}</span>
                <span className="agent-line">
                  <span className="muted agent-about">
                    {a.about}
                    {version ? ` · ${version}` : ""}
                  </span>
                  {r ? <span className={`badge ${r.style}`}>{r.badge}</span> : null}
                </span>
              </span>
            </label>
          );
        })}
      </div>
      {help ? (
        <p className="help" id={`${id}-help`} data-testid="agent-help" role="status">
          {help}
        </p>
      ) : null}
    </fieldset>
  );
}
