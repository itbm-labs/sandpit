// <AgentPicker> selects the agent of a new sandbox. Each agent is a radio
// button on a card, so the arrow keys work. A badge tells if the agent is
// ready, or needs a first download or build. The agent files of the user are
// in a group of their own below the built-in agents.

import { useEffect, useId, useMemo } from "react";
import { useCall } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import { onJobEnd } from "../../lib/jobs.ts";
import { type AgentTemplates, SandboxService, TemplateService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { type AgentOption, type AgentOptions, agentOptions, findAgent } from "./agents.ts";
import { agentReadiness } from "./model.ts";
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

/**
 * useAgentOptions loads the agents of the daemon. Before the first answer,
 * and when the call fails, the list has the built-in agents.
 */
export function useAgentOptions(): AgentOptions {
  const daemon = useDaemon();
  const { data } = useCall(() => SandboxService.Agents(), [daemon.connected]);
  return useMemo(() => agentOptions(data ?? []), [data]);
}

export interface AgentPickerProps {
  value: string;
  onChange: (agent: string) => void;
  options: AgentOptions;
  templates: AgentTemplates | null;
  /** autoFocus marks the selected agent as the first field of a dialog. */
  autoFocus?: boolean;
}

export function AgentPicker({ value, onChange, options, templates, autoFocus }: AgentPickerProps) {
  const id = useId();
  const selected = findAgent(options, value);
  const problem = selected?.problem ?? "";
  const ready = problem === "" ? (agentReadiness(templates, value)?.help ?? "") : "";
  const help = problem === "" ? (selected?.help ?? "") : "";
  const card = (a: AgentOption) => {
    const r = a.problem ? null : agentReadiness(templates, a.name);
    const version = a.problem ? "" : cleanText(templates?.agents?.find((t) => t.agent === a.name)?.version, 32);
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
            <span className="muted agent-about">{[a.about, version].filter(Boolean).join(" · ")}</span>
            {r ? <span className={`badge ${r.style}`}>{r.badge}</span> : null}
          </span>
        </span>
      </label>
    );
  };
  return (
    <fieldset className="agents" data-testid="agent-picker" aria-describedby={problem || help || ready ? `${id}-help` : undefined}>
      <legend>Agent</legend>
      <div className="agent-cards">{options.builtin.map(card)}</div>
      {options.own.length > 0 ? (
        <div role="group" aria-labelledby={`${id}-own`} data-testid="own-agents">
          <p className="agent-group" id={`${id}-own`}>
            Your agents
          </p>
          <div className="agent-cards">{options.own.map(card)}</div>
        </div>
      ) : null}
      {problem ? (
        <p className="field-error" id={`${id}-help`} data-testid="agent-problem" role="status">
          <bdi>{problem}</bdi>
        </p>
      ) : help || ready ? (
        <p className="help" id={`${id}-help`} data-testid="agent-help" role="status">
          {help ? <bdi>{help}</bdi> : null}
          {help && ready ? " " : null}
          {ready}
        </p>
      ) : null}
    </fieldset>
  );
}
