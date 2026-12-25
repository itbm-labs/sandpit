// The History screen (/history): the conversations that Sandpit copied from
// the sandboxes to this computer. /history/:id shows one of them.
//
// The titles, the folders and the names of the agents come from a sandbox or
// from the daemon, so they show only as cleaned text.

import { useCallback, useMemo, useState } from "react";
import { Ago } from "../../components/Ago.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Menu } from "../../components/Menu.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { formatBytes, formatTime, plural } from "../../lib/format.ts";
import { usePoll } from "../../lib/poll.ts";
import { href, navigate, pathFor } from "../../lib/router.ts";
import { type api, HistoryService, SandboxService, SystemService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import type { ScreenProps } from "../../routes.tsx";
import { MaxQuery } from "../sandboxes/list.ts";
import { Conversation } from "./Conversation.tsx";
import { agentsOf, filterHistory, sizeOf, titleOf } from "./model.ts";
import { copyConversation, exportItems, useHistoryActions } from "./useHistory.tsx";
import "../sandbox/sandbox.css";
import "../sandboxes/sandboxes.css";
import "./history.css";

/** HistoryInterval is the time between two loads of the list. A stop of a sandbox also loads it. */
const HistoryInterval = 30_000;

/** RowStep is the number of rows that show first, and with each click on "Show more". */
const RowStep = 100;

interface Loaded {
  list: api.HistoryEntry[] | null;
  sandboxes: api.Sandbox[];
  /** kept is false when the settings turn the history off. */
  kept: boolean;
  error: AppError | null;
}

function useHistory(): Loaded & { reload: () => void; offline: boolean } {
  const daemon = useDaemon();
  const offline = daemon.known && !daemon.connected;
  const [data, setData] = useState<Loaded>({ list: null, sandboxes: [], kept: true, error: null });
  const load = useCallback(async (signal: AbortSignal) => {
    const [list, rows, settings] = await Promise.all([attempt(HistoryService.List()), attempt(SandboxService.List()), attempt(SystemService.Settings())]);
    if (signal.aborted) {
      return;
    }
    setData((old) => ({
      list: list.error ? old.list : (list.value ?? []),
      sandboxes: rows.value?.map((r) => r.sandbox) ?? old.sandboxes,
      kept: settings.value?.find((s) => s.key === "history.keep")?.text !== "false",
      error: list.error ?? null,
    }));
  }, []);
  const reload = usePoll(load, HistoryInterval, !offline);
  useEvents({ types: [EventTypes.sandboxState] }, reload, reload);
  return { ...data, reload, offline };
}

function HistoryList() {
  const { list, sandboxes, kept, error, reload, offline } = useHistory();
  const [query, setQuery] = useState("");
  const [agent, setAgent] = useState("");
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [count, setCount] = useState(RowStep);
  const actions = useHistoryActions(sandboxes, (ids) => {
    setSelected((old) => new Set([...old].filter((id) => !ids.includes(id))));
    reload();
  });
  const all = useMemo(() => list ?? [], [list]);
  const agents = useMemo(() => agentsOf(all), [all]);
  const found = useMemo(() => filterHistory(all, query, agent), [all, query, agent]);
  const rows = found.slice(0, count);
  // Only a conversation that shows can go: the user must see what the button removes.
  const chosen = rows.filter((e) => selected.has(e.id));
  const pick = (id: string, on: boolean) => {
    const next = new Set(selected);
    if (on) {
      next.add(id);
    } else {
      next.delete(id);
    }
    setSelected(next);
  };
  return (
    <Page
      title="History"
      testId="screen-history"
      subtitle={list ? (list.length > 0 ? `${plural(list.length, "conversation", "conversations")}, ${formatBytes(sizeOf(list))}` : "The conversations of the agents") : offline ? "The daemon does not run." : "Loading the history…"}
    >
      {error && !offline ? <ErrorNote error={error} title="Cannot load the history" /> : null}
      {list && !kept ? (
        <p className="note warn" data-testid="history-off">
          <span>
            The history is off, so Sandpit does not keep new conversations. Turn it on in the <a href={href("/settings/history")}>settings</a>.
          </span>
        </p>
      ) : null}
      {list && list.length === 0 && !error ? (
        <div className="empty" data-testid="history-empty">
          <p>
            <strong>No conversations yet.</strong>
          </p>
          <p>Sandpit copies the conversations of an agent to this computer when its sandbox stops. You can then read them and continue them, also after you remove the sandbox.</p>
        </div>
      ) : null}
      {all.length > 0 ? (
        <>
          <div className="list-bar">
            <input
              type="search"
              className="input list-filter"
              placeholder="Search in titles, folders and agents"
              aria-label="Search the conversations"
              value={query}
              maxLength={MaxQuery}
              onChange={(e) => setQuery(e.target.value)}
              data-filter
              data-testid="history-search"
            />
            <select className="input" aria-label="Agent" value={agent} onChange={(e) => setAgent(e.target.value)} data-testid="history-agent">
              <option value="">All agents</option>
              {agents.map((a) => (
                <option key={a} value={a}>
                  {cleanText(a, 64)}
                </option>
              ))}
            </select>
            {chosen.length > 0 ? (
              <div className="bulk">
                <span>{chosen.length} selected</span>
                <button type="button" className="btn small danger" onClick={() => actions.remove(chosen)} disabled={offline} data-testid="history-remove">
                  Delete
                </button>
                <button type="button" className="btn small" onClick={() => setSelected(new Set())}>
                  Clear
                </button>
              </div>
            ) : null}
          </div>
          {found.length === 0 ? (
            <p className="muted" role="status">
              No conversation has this text.
            </p>
          ) : (
            <div className="table-wrap">
              <table className="table" data-low="2 5" data-mid="3" data-testid="history-table">
                <thead>
                  <tr>
                    <th scope="col">
                      <span className="th">
                        <input
                          type="checkbox"
                          className="row-select"
                          aria-label="Select all conversations of the list"
                          checked={chosen.length === rows.length}
                          onChange={(e) => setSelected(new Set(e.target.checked ? rows.map((x) => x.id) : []))}
                        />
                        Conversation
                      </span>
                    </th>
                    <th scope="col">Agent</th>
                    <th scope="col">Folder</th>
                    <th scope="col">Last change</th>
                    <th scope="col" className="num">
                      Size
                    </th>
                    <th scope="col" className="num actions-cell">
                      <span className="muted">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((e) => {
                    const title = titleOf(e, 80);
                    return (
                      <tr key={e.id} className={selected.has(e.id) ? "selected" : undefined} data-testid="history-row" data-id={e.id}>
                        <td>
                          <span className="name-cell">
                            <input type="checkbox" className="row-select" aria-label={`Select ${title}`} checked={selected.has(e.id)} onChange={(ev) => pick(e.id, ev.target.checked)} />
                            <span>
                              <a className="history-title" href={href(pathFor("/history/:id", { id: e.id }))}>
                                {titleOf(e, 240)}
                              </a>
                              <span className="cell-wrap sub">
                                <Untrusted value={e.sandbox} max={64} />
                              </span>
                            </span>
                          </span>
                        </td>
                        <td>
                          <span className="cell-clip narrow">
                            <Untrusted value={e.agent} max={64} />
                          </span>
                        </td>
                        <td>
                          <span className="cell-clip mono" title={cleanText(e.workspace, Limits.path) || undefined}>
                            <Untrusted value={e.workspace} max={Limits.path} empty="-" />
                          </span>
                        </td>
                        <td>
                          <Ago value={e.updated_at} />
                        </td>
                        <td className="num">{formatBytes(e.size_bytes)}</td>
                        <td className="actions-cell">
                          <div className="actions">
                            <button type="button" className="btn small" onClick={() => actions.goOn(e)} disabled={offline} aria-label={`Continue ${title}`}>
                              Continue
                            </button>
                            <Menu label="More" ariaLabel={`More actions for ${title}`} items={[...exportItems(e), { label: "Delete…", danger: true, onSelect: () => actions.remove([e]) }]} disabled={offline} />
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {found.length > count ? (
            <button type="button" className="btn" onClick={() => setCount(count + RowStep)}>
              Show more ({found.length - count})
            </button>
          ) : null}
          <p className="hint muted">
            Conversations can have secrets. The files are on this computer, only your user can read them, and they are not encrypted. <a href={href("/settings/history")}>Settings of the history</a>
          </p>
        </>
      ) : null}
      {actions.dialogs}
    </Page>
  );
}

const historyCrumbs = [{ label: "History", path: "/history" }] as const;

function HistoryPage({ id }: { id: string }) {
  const { list, sandboxes, error, reload, offline } = useHistory();
  const e = list?.find((x) => x.id === id) ?? null;
  const actions = useHistoryActions(sandboxes, (_, ok) => (ok ? navigate("/history") : reload()));
  const [copying, setCopying] = useState(false);
  return (
    <Page
      title={e ? titleOf(e, 90) : "Conversation"}
      crumbs={historyCrumbs}
      testId="screen-conversation"
      subtitle={
        e ? (
          <span data-testid="conversation-about">
            <Untrusted value={e.agent} max={64} />
            {e.workspace ? (
              <>
                {" "}
                · <Untrusted value={e.workspace} max={Limits.path} />
              </>
            ) : null}{" "}
            · sandbox <Untrusted value={e.sandbox} max={64} /> · {formatTime(e.updated_at)} · {formatBytes(e.size_bytes)}
          </span>
        ) : list || error ? (
          ""
        ) : (
          "Loading the conversation…"
        )
      }
      actions={
        e ? (
          <>
            <button
              type="button"
              className="btn"
              disabled={offline || copying || !e.transcript}
              onClick={() => {
                setCopying(true);
                void copyConversation(e).then(() => setCopying(false));
              }}
            >
              Copy
            </button>
            <Menu label="Export" ariaLabel="Export the conversation" items={exportItems(e)} disabled={offline} large />
            <button type="button" className="btn danger" onClick={() => actions.remove([e])} disabled={offline}>
              Delete
            </button>
            <button type="button" className="btn primary" onClick={() => actions.goOn(e)} disabled={offline}>
              Continue in a sandbox
            </button>
          </>
        ) : null
      }
    >
      {error && !offline ? <ErrorNote error={error} title="Cannot load the history" /> : null}
      {list && !e ? (
        <div className="note info" role="status" data-testid="conversation-gone">
          <p>
            The conversation is not in the history any more. Go back to the <a href={href("/history")}>History</a>.
          </p>
        </div>
      ) : null}
      {e ? <Conversation key={e.id} entry={e} /> : null}
      {actions.dialogs}
    </Page>
  );
}

export default function HistoryScreen({ params }: ScreenProps) {
  return params.id ? <HistoryPage key={params.id} id={params.id} /> : <HistoryList />;
}
