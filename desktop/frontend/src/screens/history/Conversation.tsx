// The page of one conversation (/history/:id): the messages of the user and
// of the agent, and the tool calls, which are closed until the user opens
// them. The text comes from a sandbox, and a program there can invent it:
// the page shows it only as text, never as Markdown or HTML.

import { useMemo, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { useCall } from "../../lib/call.ts";
import { formatBytes, formatTime, plural } from "../../lib/format.ts";
import { type api, HistoryService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { type Part, PartLimit, partsOf, shortText } from "./model.ts";

/** LongText shows a text with several lines. A long text shows its start and a button. */
function LongText({ value, cut = 0, mono = false }: { value: string; cut?: number; mono?: boolean }) {
  const [all, setAll] = useState(false);
  const short = shortText(value);
  const text = all || short === null ? value : short;
  return (
    <div className={mono ? "talk-text mono" : "talk-text"}>
      <Untrusted value={text} max={Math.max(1, text.length)} multiline />
      {short !== null ? (
        <button type="button" className="link-button talk-more" aria-expanded={all} onClick={() => setAll(!all)}>
          {all ? "Show less" : "Show more"}
        </button>
      ) : null}
      {cut > 0 && (all || short === null) ? <p className="muted talk-cut">{formatBytes(cut)} more are not here. Export the conversation to get them.</p> : null}
    </div>
  );
}

function PartView({ part: p }: { part: Part }) {
  const time = formatTime(p.time, true);
  switch (p.kind) {
    case "user":
    case "agent":
      return (
        <article className={`talk-part ${p.kind}`} data-testid={`talk-${p.kind}`} title={time || undefined}>
          <h2>{p.kind === "user" ? "You" : "Agent"}</h2>
          <LongText value={p.text} cut={p.cut} />
        </article>
      );
    case "note":
      return (
        <p className="muted talk-note" data-testid="talk-note">
          <Untrusted value={p.text} max={600} />
        </p>
      );
    case "tool":
      return (
        <details className="talk-tool" data-testid="talk-tool" title={time || undefined}>
          <summary>
            <strong>{cleanText(p.tool, 48) || (p.text ? "Tool" : "Result of a tool")}</strong>{" "}
            <span className="mono muted">
              <Untrusted value={p.text.split("\n", 1)[0]} max={160} />
            </span>
            {p.result?.failed ? <span className="badge bad">Failed</span> : null}
          </summary>
          <div className="talk-tool-body">
            {p.text ? <LongText value={p.text} cut={p.cut} mono /> : null}
            {p.result ? (
              <>
                <h3>Result</h3>
                {p.result.text ? <LongText value={p.result.text} cut={p.result.cut} mono /> : <p className="muted">The tool gave no text.</p>}
              </>
            ) : null}
          </div>
        </details>
      );
  }
}

export function Conversation({ entry: e }: { entry: api.HistoryEntry }) {
  const talk = useCall(() => (e.transcript ? HistoryService.Transcript(e.id) : Promise.resolve(null)), [e.id, e.updated_at, e.transcript]);
  const [count, setCount] = useState(PartLimit);
  const parts = useMemo(() => partsOf(talk.data?.items ?? []), [talk.data]);
  if (!e.transcript) {
    return (
      <div className="note info" data-testid="talk-none">
        <p>
          Sandpit cannot show the conversations of the agent <Untrusted value={e.agent} max={64} />. To read it, continue it in a sandbox, or export the files of the agent.
        </p>
      </div>
    );
  }
  const earlier = talk.data?.earlier ?? 0;
  return (
    <div className="talk" data-testid="talk">
      <ErrorNote error={talk.error} title="Cannot read the conversation" />
      {talk.loading && !talk.data ? <p className="muted">Loading the conversation…</p> : null}
      {earlier > 0 ? (
        <p className="note info">
          The conversation is long. {plural(earlier, "part", "parts")} from its start {earlier === 1 ? "is" : "are"} not here. Export it to get all parts.
        </p>
      ) : null}
      {talk.data && parts.length === 0 ? <p className="muted">The conversation has no messages.</p> : null}
      {parts.slice(0, count).map((p, i) => (
        <PartView key={i} part={p} />
      ))}
      {parts.length > count ? (
        <button type="button" className="btn" onClick={() => setCount(count + PartLimit)} data-testid="talk-next">
          Show the next {Math.min(PartLimit, parts.length - count)} of {plural(parts.length - count, "part", "parts")}
        </button>
      ) : null}
    </div>
  );
}
