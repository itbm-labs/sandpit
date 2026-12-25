// The bar over the sandbox list: the filter by text and by state. While
// sandboxes are selected, it also has the actions on the selection.

import type { api, SandboxRow } from "../../lib/services.ts";
import { plural } from "../../lib/format.ts";
import { type BulkAction, bulkTargets, countStates, type ListView, MaxQuery, setListView, type StateFilter, StateFilters } from "./list.ts";
import { Offline } from "./model.ts";

export interface ListBarProps {
  /** rows are all sandboxes, before the filter. */
  rows: readonly SandboxRow[];
  view: ListView;
  /** selected are the selected sandboxes that show. */
  selected: readonly api.Sandbox[];
  busy: Readonly<Record<string, string>>;
  onBulk: (action: BulkAction, targets: api.Sandbox[]) => void;
  onClear: () => void;
  /** offline tells that the daemon does not answer: then no action can work. */
  offline?: boolean;
}

export function ListBar({ rows, view, selected, busy, onBulk, onClear, offline = false }: ListBarProps) {
  const counts = countStates(rows);
  return (
    <div className="list-bar">
      <input
        type="search"
        className="input list-filter"
        placeholder="Filter by name, agent, folder or state"
        aria-label="Filter the sandboxes"
        aria-keyshortcuts="/"
        title="Press / to go to the filter"
        value={view.query}
        maxLength={MaxQuery}
        autoComplete="off"
        spellCheck={false}
        onChange={(e) => setListView({ query: e.target.value })}
        onKeyDown={(e) => {
          if (e.key === "Escape" && view.query !== "") {
            e.preventDefault();
            setListView({ query: "" });
          }
        }}
        data-filter
        data-testid="sandbox-filter"
      />
      <select
        className="input"
        aria-label="Show the sandboxes with this state"
        value={view.state}
        onChange={(e) => setListView({ state: e.target.value as StateFilter })}
        data-testid="sandbox-state-filter"
      >
        {StateFilters.map((f) => (
          <option key={f.value} value={f.value}>
            {f.label} ({counts[f.value]})
          </option>
        ))}
      </select>
      {selected.length > 0 ? <Bulk selected={selected} busy={busy} onBulk={onBulk} onClear={onClear} offline={offline} /> : null}
    </div>
  );
}

// The reason why an action is not possible for the selection.
const reasons: Record<BulkAction, string> = {
  start: "No selected sandbox is stopped",
  stop: "No selected sandbox runs",
  remove: "Wait until the selected sandboxes are ready",
};

type BulkProps = Pick<ListBarProps, "selected" | "busy" | "onBulk" | "onClear"> & { offline: boolean };

function Bulk({ selected, busy, onBulk, onClear, offline }: BulkProps) {
  const button = (action: BulkAction, verb: string, dots = "") => {
    const targets = bulkTargets(action, selected, busy);
    const what = plural(targets.length, "sandbox", "sandboxes");
    return (
      <button
        type="button"
        className={action === "remove" ? "btn small danger" : "btn small"}
        disabled={offline || targets.length === 0}
        onClick={() => onBulk(action, targets)}
        title={offline ? Offline : targets.length === 0 ? reasons[action] : `${verb} ${what}`}
        data-testid={`bulk-${action}`}
      >
        {verb}
        {targets.length > 0 ? ` ${targets.length}` : ""}
        {dots}
      </button>
    );
  };
  return (
    <div className="bulk" role="group" aria-label="Actions on the selected sandboxes" data-testid="bulk-bar">
      <span role="status">{selected.length} selected</span>
      {button("start", "Start")}
      {button("stop", "Stop")}
      {button("remove", "Remove", "…")}
      <button type="button" className="btn small" onClick={onClear} aria-label="Clear the selection">
        Clear
      </button>
    </div>
  );
}
