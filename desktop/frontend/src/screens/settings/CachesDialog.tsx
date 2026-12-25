// The dialog "Package caches" of the disk use: the caches that sandboxes
// share, and their removal. At first, the caches that no sandbox has are
// selected, as "sandpit cache prune" does. The daemon does not remove a
// cache that a running sandbox uses.
//
// The folders and the names of the sandboxes come from the daemon.

import { useEffect, useState } from "react";
import { Ago } from "../../components/Ago.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { cachesSize, isForAll, isFree } from "../../lib/caches.ts";
import { attempt, eachAtOnce, MaxAtOnce, useCall } from "../../lib/call.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { formatBytes, plural } from "../../lib/format.ts";
import { SystemService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";

export function CachesDialog({ onClose }: { onClose: () => void }) {
  const { data, error, loading, reload } = useCall(() => SystemService.PackageCaches(), []);
  const [picked, setPicked] = useState<ReadonlySet<string> | null>(null);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<AppError | null>(null);
  const [done, setDone] = useState("");
  const list = data ?? [];
  useEffect(() => {
    if (data) {
      setPicked((p) => new Set(data.filter((c) => !c.in_use && (p ? p.has(c.id) : isFree(c))).map((c) => c.id)));
    }
  }, [data]);
  const chosen = list.filter((c) => picked?.has(c.id));

  const remove = async () => {
    setBusy(true);
    setFailure(null);
    setDone("");
    const gone: typeof list = [];
    let first: AppError | null = null;
    await eachAtOnce(chosen, MaxAtOnce, async (c) => {
      const r = await attempt(SystemService.RemovePackageCache(c.id));
      if (r.error && r.error.code !== Codes.notFound) {
        first ??= r.error;
      } else {
        gone.push(c);
      }
    });
    setFailure(first);
    if (gone.length > 0) {
      setDone(`Sandpit removed ${plural(gone.length, "cache", "caches")} (${formatBytes(cachesSize(gone))}).`);
    }
    setBusy(false);
    reload();
  };

  return (
    <Modal
      title="Package caches"
      onClose={onClose}
      wide
      testId="caches-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Close
          </button>
          <button type="button" className="btn danger solid" onClick={() => void remove()} disabled={busy || loading || chosen.length === 0} data-testid="caches-remove">
            {busy ? "Removing…" : chosen.length === 0 ? "Remove" : `Remove ${plural(chosen.length, "cache", "caches")} (${formatBytes(cachesSize(chosen))})`}
          </button>
        </>
      }
    >
      <div className="caches">
        <p>A package cache keeps the downloads of a package manager for your sandboxes. When you remove a cache, the next sandbox gets its packages from the network again.</p>
        <ErrorNote error={error} title="Cannot load the package caches" />
        <ErrorNote error={failure} title="Cannot remove a cache" onDismiss={() => setFailure(null)} />
        {done ? (
          <p className="note info" role="status" data-testid="caches-done">
            {done}
          </p>
        ) : null}
        {!data && !error ? <p className="muted">Loading the caches…</p> : null}
        {data && list.length === 0 ? <p className="muted">There are no package caches.</p> : null}
        {list.length > 0 ? (
          <ul className="cache-list">
            {list.map((c) => (
              <li key={c.id} data-testid="cache-row">
                <label className="check">
                  <input
                    type="checkbox"
                    checked={picked?.has(c.id) ?? false}
                    disabled={busy || c.in_use}
                    onChange={(e) => {
                      const next = new Set(picked);
                      if (e.target.checked) {
                        next.add(c.id);
                      } else {
                        next.delete(c.id);
                      }
                      setPicked(next);
                    }}
                  />
                  <span className="cache-text">
                    <span className="cache-head">
                      <strong className="mono">
                        <Untrusted value={c.name} max={40} />
                      </strong>
                      {isForAll(c) ? <span className="badge warn">All projects</span> : null}
                      {c.in_use ? <span className="badge ok">In use</span> : null}
                    </span>
                    {isForAll(c) ? null : <Untrusted value={c.project} max={Limits.path} className="mono" empty="Unknown project" />}
                    <span className="muted">
                      {(c.sandboxes ?? []).length > 0 ? `Sandboxes: ${cleanText((c.sandboxes ?? []).join(", "), 300)}` : "No sandbox has this cache"} · Last use: <Ago value={c.used_at} empty="not known" />
                    </span>
                  </span>
                  <span className="cache-size">{formatBytes(c.size_bytes) || <span className="muted">-</span>}</span>
                </label>
              </li>
            ))}
          </ul>
        ) : null}
        {list.some((c) => c.in_use) ? <p className="muted">To remove a cache in use, stop its sandboxes first.</p> : null}
      </div>
    </Modal>
  );
}
