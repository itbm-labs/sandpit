// <ChangeList> is the tree of the changes in the Changes tab: a box that
// selects each file or folder, the kind of the change, its lines, and a
// mark on the files that the user viewed. The names come from the guest.
// The comparison of two checkpoints uses the tree with no boxes.
//
// The tree has the keys of a tree in a native app: the arrow keys, Home
// and End move, Space selects, and Enter opens a file or a folder.

import { type KeyboardEvent, useEffect, useMemo, useRef, useState } from "react";
import { Icon } from "../../components/Icon.tsx";
import type { api } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { type ChangeNode, type ChangeRow, changeRows, type ChangeTree, foldersOver, isFolder, kindOf, picker, versionOf } from "./review.ts";

/** RowPage is the number of rows that the tree shows first, and adds with "Show more". */
const RowPage = 1000;

/** MaxIndent is the most levels that move a row to the right. */
const MaxIndent = 10;

export interface ChangeListProps {
  tree: ChangeTree;
  /** current is the path of the change that the tab shows. */
  current: string;
  closed: ReadonlySet<string>;
  selected: ReadonlySet<string>;
  viewed: ReadonlySet<string>;
  disabled: boolean;
  onShow: (path: string) => void;
  onClosed: (path: string, closed: boolean) => void;
  /** onToggle selects or clears a file or a folder. With no onToggle, the tree has no boxes. */
  onToggle?: (node: ChangeNode) => void;
}

function lineText(c: api.ReviewChange): string {
  const add = c.lines_added ?? 0;
  const del = c.lines_deleted ?? 0;
  return c.binary || (c.lines_added == null && c.lines_deleted == null) ? "" : `, ${add} added and ${del} removed lines`;
}

/** rowName is the name of a row for a screen reader. */
function rowName(r: ChangeRow, viewed: boolean): string {
  const c = r.node.change;
  const name = cleanText(r.label, Limits.path);
  if (!c) {
    return `${name}, folder`;
  }
  const kind = kindOf(c).label.toLowerCase();
  return [
    `${name}, ${isFolder(c) ? "folder, " : ""}${kind}${isFolder(c) ? "" : lineText(c)}`,
    c.conflict ? "conflict" : "",
    c.refused ? "refused" : "",
    viewed ? "viewed" : "",
  ]
    .filter(Boolean)
    .join(", ");
}

export function ChangeList({ tree, current, closed, selected, viewed, disabled, onShow, onClosed, onToggle }: ChangeListProps) {
  const all = useMemo(() => changeRows(tree, closed), [tree, closed]);
  const [limit, setLimit] = useState(RowPage);
  const picked = useMemo(() => picker(tree, selected), [tree, selected]);
  const box = useRef<HTMLDivElement>(null);
  const [focused, setFocused] = useState("");

  const currentAt = all.findIndex((r) => r.node.path === current);
  const rows = all.slice(0, Math.max(limit, currentAt + 1));
  // One row takes the Tab key: the row that had the focus, or the file that shows.
  const stop = [focused, current].find((p) => rows.some((r) => r.node.path === p)) ?? rows[0]?.node.path;

  const rowAt = (path: string) => Array.from(box.current?.querySelectorAll<HTMLElement>('[role="treeitem"]') ?? []).find((el) => el.dataset.path === path);
  useEffect(() => {
    Array.from(box.current?.querySelectorAll<HTMLElement>('[aria-current="true"]') ?? [])[0]?.scrollIntoView?.({ block: "nearest" });
  }, [current]);

  const focus = (r: ChangeRow | undefined) => {
    if (r) {
      setFocused(r.node.path);
      rowAt(r.node.path)?.focus();
    }
  };
  const open = (r: ChangeRow) => {
    if (r.node.change && (r.open === undefined || !isFolder(r.node.change))) {
      onShow(r.node.path);
    } else if (r.open !== undefined) {
      onClosed(r.node.path, r.open);
    }
  };
  const onKey = (e: KeyboardEvent, r: ChangeRow) => {
    if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) {
      return;
    }
    const at = rows.indexOf(r);
    switch (e.key) {
      case "ArrowDown":
        focus(rows[at + 1]);
        break;
      case "ArrowUp":
        focus(rows[at - 1]);
        break;
      case "Home":
        focus(rows[0]);
        break;
      case "End":
        focus(rows.at(-1));
        break;
      case "ArrowRight":
        if (r.open === false) {
          onClosed(r.node.path, false);
        } else if (r.open) {
          focus(rows[at + 1]);
        }
        break;
      case "ArrowLeft":
        if (r.open) {
          onClosed(r.node.path, true);
        } else {
          focus(rows.find((x) => x.node.path === r.parent));
        }
        break;
      case "Enter":
        open(r);
        break;
      case " ":
        if (!disabled) {
          onToggle?.(r.node);
        }
        break;
      default:
        return;
    }
    e.preventDefault();
    e.stopPropagation();
  };

  return (
    <div className="change-list" ref={box}>
      <div role="tree" aria-label="Changed files" aria-multiselectable={onToggle ? "true" : undefined} data-testid="change-tree">
        {rows.map((r) => {
          const c = r.node.change;
          const state = picked(r.node);
          const seen = !!c && viewed.has(versionOf(c));
          const kind = c ? kindOf(c) : null;
          const folder = r.open !== undefined || (!!c && isFolder(c));
          return (
            <div
              key={r.node.path}
              role="treeitem"
              className={`change-row${folder ? " folder" : ""}${seen ? " viewed" : ""}`}
              aria-level={r.level}
              aria-posinset={r.position}
              aria-setsize={r.size}
              aria-expanded={r.open}
              aria-checked={!onToggle ? undefined : state === "some" ? "mixed" : state === "all"}
              aria-disabled={disabled || undefined}
              aria-current={r.node.path === current ? "true" : undefined}
              aria-label={rowName(r, seen)}
              tabIndex={r.node.path === stop ? 0 : -1}
              title={cleanText(r.node.path, Limits.path)}
              style={{ paddingLeft: 6 + 14 * Math.min(r.level - 1, MaxIndent) }}
              data-testid="change-row"
              data-path={r.node.path}
              data-kind={kind?.name}
              onFocus={() => setFocused(r.node.path)}
              onClick={() => open(r)}
              onKeyDown={(e) => onKey(e, r)}
            >
              <span className={`change-turn${r.open ? " open" : ""}`}>{r.open === undefined ? null : <Icon name="chevron" />}</span>
              {onToggle ? (
                <span
                  className="tick"
                  data-state={state}
                  data-testid="change-tick"
                  onClick={(e) => {
                    e.stopPropagation();
                    if (!disabled) {
                      onToggle(r.node);
                    }
                  }}
                />
              ) : null}
              {folder ? <Icon name="folder" /> : null}
              <bdi className="change-name untrusted" data-testid="change-path">
                {cleanText(r.label, Limits.path)}
              </bdi>
              {c?.conflict ? <span className="change-flag bad">!</span> : null}
              {c?.refused ? <span className="change-flag bad">×</span> : null}
              {seen ? <Icon name="done" /> : null}
              {kind ? <span className={`change-kind ${kind.style}`}>{kind.letter}</span> : null}
            </div>
          );
        })}
      </div>
      {rows.length < all.length ? (
        <button type="button" className="btn small change-more" onClick={() => setLimit(rows.length + RowPage)}>
          Show more ({(all.length - rows.length).toLocaleString("en-GB")})
        </button>
      ) : null}
    </div>
  );
}

/** openTo returns the closed folders without the folders over a path. */
export function openTo(closed: ReadonlySet<string>, path: string): ReadonlySet<string> {
  const over = foldersOver(path).filter((p) => closed.has(p));
  if (over.length === 0) {
    return closed;
  }
  const next = new Set(closed);
  over.forEach((p) => next.delete(p));
  return next;
}
