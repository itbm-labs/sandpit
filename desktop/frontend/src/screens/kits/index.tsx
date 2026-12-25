// The Kits screen (/kits): the kits in the kit store, the kit pulls that run, the inspection of a composition of
// kits, the stored kit grants, the volumes and host-mount folders of kits,
// and the kit builds with their output.
//
//   - Pull starts an operation on the daemon. The screen shows its progress
//     from the operation events and waits for its end with
//     SandboxService.Wait.
//   - Build runs "sandpit kit build" on the host. The output comes as
//     "sandpit:kit-build" events.
//   - Inspect shows what kits ask for, and what a stored grant does not
//     cover yet. "Store a grant" stores a grant for the shown surface.
//
// Kit names, descriptions, types, paths and build output come from the
// kits, from registries and from builder sandboxes: the screen shows them
// only as text. The screen never loads the icon of a kit.

import { useCallback, useEffect, useRef, useState } from "react";
import { Ago } from "../../components/Ago.tsx";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { RefName } from "../../components/RefName.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { checkDaemon, useDaemon } from "../../lib/daemon.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { EventNames, EventTypes, useEvents } from "../../lib/events.ts";
import { formatBytes, plural } from "../../lib/format.ts";
import { acceptedTypes, formatKitLine, identityParts, shortType, sortKits } from "../../lib/kits.ts";
import { type api, type BuildInfo, KitService, type KitGrant, type KitInspection, SandboxService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { BuildOutput, stateBadge } from "../templates/BuildOutput.tsx";
import { buildState, BuildStateText, buildTitle, type OpView, progressOf } from "../templates/model.ts";
import { useBuilds } from "../templates/useBuilds.ts";
import { KitBuildDialog, KitInspectDialog, KitPullDialog } from "./KitDialogs.tsx";
import { KitInspectPanel } from "./KitInspect.tsx";
import "../../components/kits.css";
import "../templates/templates.css";

/** Dialog is the dialog that shows. */
type Dialog =
  | { kind: "pull" }
  | { kind: "build" }
  | { kind: "inspect"; initial: string }
  | { kind: "remove"; kit: api.Kit }
  | { kind: "grant" }
  | { kind: "revoke"; grant: KitGrant }
  | { kind: "volume"; volume: api.Volume }
  | { kind: "mount"; mount: api.HostMount };

/** Inspect is the composition that the inspection panel shows. */
interface Inspect {
  kits: api.KitRefArgs[];
  off: string[];
  result: KitInspection | null;
  loading: boolean;
  error: AppError | null;
}

/** Lists are the lists of the screen. null: not loaded. */
interface Lists {
  kits: api.Kit[] | null;
  grants: KitGrant[] | null;
  volumes: api.Volume[] | null;
  mounts: api.HostMount[] | null;
}

/** MaxRows is the most rows of each table. */
const MaxRows = 500;

function InUse({ inUse }: { inUse: boolean | null | undefined }) {
  return inUse ? <span className="badge ok">In use</span> : <span className="muted nowrap">Not used</span>;
}

/** MaxParts is the most kits of an identity that a row shows. A composition has at most 32 kits. */
const MaxParts = 32;

/** Identity shows the kits of a grant or of a host folder, one on each line. */
function Identity({ value }: { value: unknown }) {
  return (
    <span className="kit-identity">
      {identityParts(value)
        .slice(0, MaxParts)
        .map((ref, i) => (
          <RefName key={i} value={ref} label="the reference of the kit" />
        ))}
    </span>
  );
}

export default function KitsScreen() {
  const daemon = useDaemon();
  const offline = daemon.known && !daemon.connected;
  const [lists, setLists] = useState<Lists>({ kits: null, grants: null, volumes: null, mounts: null });
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [note, setNote] = useState("");
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [ops, setOps] = useState<OpView[]>([]);
  const [inspect, setInspect] = useState<Inspect | null>(null);
  const opsRef = useRef<OpView[]>([]);
  const inspectSeq = useRef(0);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  useEffect(() => {
    opsRef.current = ops;
  }, [ops]);

  const load = useCallback(async () => {
    const [kits, grants, volumes, mounts] = await Promise.all([
      attempt(KitService.List()),
      attempt(KitService.Grants()),
      attempt(KitService.Volumes("")),
      attempt(KitService.HostMounts("")),
    ]);
    if (!live.current) {
      return;
    }
    const err = kits.error ?? grants.error ?? volumes.error ?? mounts.error ?? null;
    setLoadError(err);
    if (err?.code === Codes.unavailable) {
      void checkDaemon();
    }
    setLists((old) => ({
      kits: kits.value ? sortKits(kits.value) : old.kits,
      grants: grants.value ?? old.grants,
      volumes: volumes.value ?? old.volumes,
      mounts: mounts.value ?? old.mounts,
    }));
  }, []);

  useEffect(() => {
    if (!offline) {
      void load();
    }
  }, [load, offline]);

  const builds = useBuilds(
    {
      event: EventNames.kitBuild,
      list: () => KitService.Builds(),
      log: (id) => KitService.BuildLog(id),
      cancel: (id) => KitService.CancelBuild(id),
    },
    () => void load(),
  );

  // The progress of a pull comes in operation events.
  useEvents(
    { types: [EventTypes.operation] },
    (ev) => {
      const id = typeof ev.data.id === "string" ? ev.data.id : "";
      const progress = progressOf(ev.data);
      if (id && progress && opsRef.current.some((o) => o.id === id)) {
        setOps((list) => list.map((o) => (o.id === id ? { ...o, progress } : o)));
      }
    },
    () => void load(),
  );

  const track = async (view: OpView) => {
    setOps((list) => [...list.filter((o) => o.id !== view.id), view]);
    try {
      await SandboxService.Wait(view.id);
      if (live.current) {
        setNote(`Pulled the kit ${view.ref}.`);
      }
    } catch (err) {
      if (live.current) {
        setFailure({ title: `Cannot pull ${cleanText(view.ref, 200)}`, error: toAppError(err) });
      }
    }
    setOps((list) => list.filter((o) => o.id !== view.id));
    void load();
  };

  // runInspect inspects a composition with the types to turn off.
  const runInspect = useCallback(async (kits: api.KitRefArgs[], off: string[]) => {
    const seq = ++inspectSeq.current;
    setInspect((old) => ({ kits, off, result: old && old.kits === kits ? old.result : null, loading: true, error: null }));
    const r = await attempt(KitService.Inspect({ kits, reject_capabilities: off }));
    if (!live.current || seq !== inspectSeq.current) {
      return;
    }
    setInspect({ kits, off, result: r.value ?? null, loading: false, error: r.error ?? null });
  }, []);

  const closeInspect = () => {
    inspectSeq.current++;
    setInspect(null);
  };

  const run = async (title: string, call: PromiseLike<unknown>, done: string) => {
    setDialog(null);
    setFailure(null);
    const r = await attempt(call);
    if (!live.current) {
      return false;
    }
    if (r.error) {
      setFailure({ title, error: r.error });
    } else {
      setNote(done);
    }
    void load();
    return !r.error;
  };

  const grant = async () => {
    if (!inspect?.result) {
      return;
    }
    const { kits, off, result } = inspect;
    const ok = await run(
      "Cannot store the grant",
      KitService.Grant({ kits, accept: acceptedTypes(result.capabilities, off), reject_capabilities: off }),
      "Stored a grant for the kits.",
    );
    if (ok) {
      void runInspect(kits, off);
    }
  };

  const kits = lists.kits ?? [];
  const grants = lists.grants ?? [];
  const volumes = lists.volumes ?? [];
  const mounts = lists.mounts ?? [];
  const buildRows = [...builds.builds].sort((a, b) => b.started_at.localeCompare(a.started_at));
  const selectedBuild = builds.builds.find((b) => b.id === builds.selected) ?? null;
  const subtitle = lists.kits
    ? `${plural(kits.length, "kit", "kits")}, ${plural(grants.length, "grant", "grants")}, ${plural(volumes.length, "volume", "volumes")}`
    : "Loading the kits…";

  const cancelBuild = async (b: BuildInfo) => {
    const err = await builds.cancel(b);
    if (err && live.current) {
      setFailure({ title: "Cannot cancel the build", error: err });
    }
  };

  return (
    <Page
      title="Kits"
      testId="screen-kits"
      subtitle={subtitle}
      actions={
        <>
          <button type="button" className="btn" onClick={() => void load()} disabled={offline}>
            Refresh
          </button>
          <button type="button" className="btn" onClick={() => setDialog({ kind: "inspect", initial: "" })} disabled={offline}>
            Inspect kits
          </button>
          <button type="button" className="btn" onClick={() => setDialog({ kind: "build" })}>
            Build a kit
          </button>
          <button type="button" className="btn primary" onClick={() => setDialog({ kind: "pull" })} disabled={offline}>
            Pull a kit
          </button>
        </>
      }
    >
      {loadError && !offline ? <ErrorNote error={loadError} title="Cannot list the kits" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {note ? (
        <div className="note info" role="status" data-testid="kits-note">
          <p>
            <Untrusted value={note} max={Limits.message} />
          </p>
          <button type="button" className="btn small" onClick={() => setNote("")} aria-label="Close the message">
            Close
          </button>
        </div>
      ) : null}

      {ops.length > 0 ? (
        <section className="tpl-section" aria-labelledby="kit-ops-title">
          <h2 id="kit-ops-title">Running</h2>
          <ul className="tpl-ops" data-testid="kit-ops">
            {ops.map((op) => (
              <li key={op.id} className="tpl-op" data-testid="kit-op">
                <span className="badge info">Pull</span>
                <span className="tpl-op-text">
                  Pulling{" "}
                  <span className="mono">
                    <Untrusted value={op.ref} max={Limits.path} />
                  </span>
                </span>
                <span className="muted tpl-op-progress">
                  <Untrusted value={op.progress} max={Limits.message} empty="Waiting…" />
                </span>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      <section className="tpl-section" aria-labelledby="kits-title">
        <h2 id="kits-title">Kits</h2>
        <p className="muted">
          A kit adds tools and permissions to a sandbox. A sandbox with kits asks for an approval when the kits need permissions that no grant covers.
        </p>
        <div className="table-wrap">
          <table className="table" data-low="2 4" data-mid="5" data-testid="kits-table">
            <thead>
              <tr>
                <th scope="col">Kit</th>
                <th scope="col">Kind</th>
                <th scope="col">Capabilities</th>
                <th scope="col" className="num">
                  Size
                </th>
                <th scope="col">Pulled</th>
                <th scope="col">Use</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {kits.slice(0, MaxRows).map((k) => {
                const ref = cleanText(k.ref, 200);
                return (
                  <tr key={k.id} data-testid="kit-row" data-ref={cleanText(k.ref, Limits.path)}>
                    <td>
                      {k.display_name || k.version ? (
                        <span className="kit-name">
                          <Untrusted value={k.display_name} max={Limits.short} empty="" />{" "}
                          <Untrusted value={k.version} max={64} empty="" className="muted" />
                        </span>
                      ) : null}
                      <RefName value={k.ref} label="the reference of the kit" />
                      {k.description ? (
                        <span className="cell-wrap muted kit-description">
                          <Untrusted value={k.description} max={300} />
                        </span>
                      ) : null}
                    </td>
                    <td className="nowrap">
                      <Untrusted value={k.kind} max={32} />
                    </td>
                    <td>
                      <span className="cell-wrap mono">
                        <Untrusted value={(k.capabilities ?? []).map(shortType).join(", ")} max={Limits.message} empty="None" />
                      </span>
                    </td>
                    <td className="num nowrap">{formatBytes(k.size_bytes)}</td>
                    <td>
                      <Ago value={k.pulled_at} />
                    </td>
                    <td>
                      <InUse inUse={k.in_use} />
                    </td>
                    <td className="actions-cell">
                      <div className="actions">
                        <button
                          type="button"
                          className="btn small"
                          onClick={() => void runInspect([{ ref: k.ref }], [])}
                          disabled={offline}
                          aria-label={`Inspect ${ref}`}
                        >
                          Inspect
                        </button>
                        <button
                          type="button"
                          className="btn small danger"
                          onClick={() => setDialog({ kind: "remove", kit: k })}
                          disabled={offline || k.in_use === true}
                          title={k.in_use ? "A sandbox uses this kit. Remove the sandbox first." : undefined}
                          aria-label={`Remove ${ref}`}
                        >
                          Remove
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })}
              {kits.length === 0 ? (
                <tr>
                  <td colSpan={7} className="empty" data-testid="kits-empty">
                    {lists.kits ? "There are no kits. Pull a kit, or build one." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
        {inspect ? (
          <KitInspectPanel
            kits={inspect.kits}
            inspection={inspect.result}
            loading={inspect.loading}
            error={inspect.error}
            off={inspect.off}
            offline={offline}
            onToggle={(type, on) => {
              const off = on ? inspect.off.filter((t) => t !== type) : inspect.off.includes(type) ? inspect.off : [...inspect.off, type];
              void runInspect(inspect.kits, off);
            }}
            onGrant={() => setDialog({ kind: "grant" })}
            onEdit={() => setDialog({ kind: "inspect", initial: inspect.kits.map(formatKitLine).join("\n") })}
            onClose={closeInspect}
          />
        ) : null}
      </section>

      <section className="tpl-section" aria-labelledby="grants-title">
        <h2 id="grants-title">Grants</h2>
        <p className="muted">
          A grant stores your “Always” answer for a set of kits with their arguments. Sandboxes with these kits get the stored permissions and do not
          ask again. Revoke a grant to be asked again.
        </p>
        <div className="table-wrap">
          <table className="table" data-mid="2" data-testid="grants-table">
            <thead>
              <tr>
                <th scope="col">Kits</th>
                <th scope="col">Approved</th>
                <th scope="col">Turned off</th>
                <th scope="col">Permissions</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {grants.slice(0, MaxRows).map((g) => (
                <tr key={g.id} data-testid="grant-row">
                  <td>
                    <Identity value={g.identity} />
                  </td>
                  <td>
                    <Ago value={g.approved_at} />
                  </td>
                  <td>
                    <span className="mono">
                      <Untrusted value={(g.rejected ?? []).map(shortType).join(", ")} max={Limits.message} empty="None" />
                    </span>
                  </td>
                  <td>
                    {(g.surface ?? []).length === 0 ? (
                      <span className="muted">None</span>
                    ) : (
                      <details>
                        <summary>{plural((g.surface ?? []).length, "entry", "entries")}</summary>
                        <ul className="kit-list mono" data-testid="grant-surface">
                          {(g.surface ?? []).slice(0, MaxRows).map((l, i) => (
                            <li key={i}>
                              <Untrusted value={l} max={Limits.path} />
                            </li>
                          ))}
                        </ul>
                      </details>
                    )}
                  </td>
                  <td className="actions-cell">
                    <div className="actions">
                      <button
                        type="button"
                        className="btn small danger"
                        onClick={() => setDialog({ kind: "revoke", grant: g })}
                        disabled={offline}
                        aria-label={`Revoke the grant ${cleanText(g.id, 64)}`}
                      >
                        Revoke
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
              {grants.length === 0 ? (
                <tr>
                  <td colSpan={5} className="empty" data-testid="grants-empty">
                    {lists.grants ? "There are no grants." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </section>

      <section className="tpl-section" aria-labelledby="volumes-title">
        <h2 id="volumes-title">Volumes</h2>
        <p className="muted">
          A kit volume keeps data between the starts of a sandbox. A block volume stays when you remove its sandbox, and a new sandbox with the same name
          gets it again.
        </p>
        <div className="table-wrap">
          <table className="table" data-low="4" data-mid="3" data-testid="volumes-table">
            <thead>
              <tr>
                <th scope="col">Volume</th>
                <th scope="col">Sandbox</th>
                <th scope="col">Path</th>
                <th scope="col">Storage</th>
                <th scope="col" className="num">
                  Used
                </th>
                <th scope="col">Use</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {volumes.slice(0, MaxRows).map((v) => (
                <tr key={`${v.sandbox}/${v.name}`} data-testid="volume-row">
                  <td className="mono">
                    <Untrusted value={v.name} max={64} />
                  </td>
                  <td>
                    <Untrusted value={v.sandbox} max={Limits.short} />
                  </td>
                  <td>
                    <span className="cell-clip mono">
                      <Untrusted value={v.path} max={Limits.path} />
                    </span>
                  </td>
                  <td>
                    <Untrusted value={v.storage} max={32} />
                  </td>
                  <td className="num nowrap">
                    {formatBytes(v.used_bytes)}
                    {v.size_bytes ? <span className="muted"> of {formatBytes(v.size_bytes)}</span> : null}
                  </td>
                  <td>
                    <InUse inUse={v.in_use} />
                  </td>
                  <td className="actions-cell">
                    <div className="actions">
                      <button
                        type="button"
                        className="btn small danger"
                        onClick={() => setDialog({ kind: "volume", volume: v })}
                        disabled={offline || v.in_use}
                        title={v.in_use ? "A running sandbox uses this volume. Stop the sandbox first." : undefined}
                        aria-label={`Remove the volume ${cleanText(v.name, 64)}`}
                      >
                        Remove
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
              {volumes.length === 0 ? (
                <tr>
                  <td colSpan={7} className="empty" data-testid="volumes-empty">
                    {lists.volumes ? "There are no kit volumes." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </section>

      <section className="tpl-section" aria-labelledby="mounts-title">
        <h2 id="mounts-title">Host folders</h2>
        <p className="muted">A kit can ask for a folder on this computer (host-mount@1). The daemon makes the folder and keeps it for the kit.</p>
        <div className="table-wrap">
          <table className="table" data-low="3" data-mid="4" data-testid="mounts-table">
            <thead>
              <tr>
                <th scope="col">Guest path</th>
                <th scope="col">Host folder</th>
                <th scope="col">Kits</th>
                <th scope="col" className="num">
                  Size
                </th>
                <th scope="col">Use</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {mounts.slice(0, MaxRows).map((m) => (
                <tr key={m.id} data-testid="mount-row">
                  <td>
                    <span className="cell-clip mono">
                      <Untrusted value={m.path} max={Limits.path} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-clip mono">
                      <Untrusted value={m.host_path} max={Limits.path} />
                    </span>
                  </td>
                  <td>
                    <Identity value={m.identity} />
                  </td>
                  <td className="num nowrap">{formatBytes(m.size_bytes)}</td>
                  <td>
                    <InUse inUse={m.in_use} />
                  </td>
                  <td className="actions-cell">
                    <div className="actions">
                      <button
                        type="button"
                        className="btn small danger"
                        onClick={() => setDialog({ kind: "mount", mount: m })}
                        disabled={offline || m.in_use === true}
                        title={m.in_use ? "A sandbox uses this folder. Remove the sandbox first." : undefined}
                        aria-label={`Remove the host folder ${cleanText(m.path, 200)}`}
                      >
                        Remove
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
              {mounts.length === 0 ? (
                <tr>
                  <td colSpan={6} className="empty" data-testid="mounts-empty">
                    {lists.mounts ? "There are no host folders of kits." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </section>

      <section className="tpl-section" aria-labelledby="kit-builds-title">
        <h2 id="kit-builds-title">Kit builds</h2>
        <p className="muted">A kit build runs “sandpit kit build” on this computer. The app keeps the output of the last builds.</p>
        <div className="table-wrap">
          <table className="table" data-testid="kit-builds-table">
            <thead>
              <tr>
                <th scope="col">Build</th>
                <th scope="col">Started</th>
                <th scope="col">State</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {buildRows.map((b) => {
                const st = buildState(b);
                const name = cleanText(buildTitle(b.request), Limits.path);
                return (
                  <tr key={b.id} data-testid="kit-build-row" data-state={st} className={b.id === builds.selected ? "tpl-selected" : undefined}>
                    <td>
                      <span className="cell-clip mono">{name}</span>
                    </td>
                    <td>
                      <Ago value={b.started_at} />
                    </td>
                    <td>
                      <span className={`badge ${stateBadge[st]}`}>{BuildStateText[st]}</span>
                      {b.done && st === "failed" ? (
                        <span className="muted tpl-build-error">
                          {" "}
                          <Untrusted value={b.error || `exit code ${b.exit_code}`} max={300} />
                        </span>
                      ) : null}
                    </td>
                    <td className="actions-cell">
                      <div className="actions">
                        <button type="button" className="btn small" onClick={() => void builds.showLog(b.id)} aria-label={`Show the output of ${name}`}>
                          Output
                        </button>
                        {!b.done ? (
                          <button
                            type="button"
                            className="btn small danger"
                            onClick={() => void cancelBuild(b)}
                            disabled={b.cancelled}
                            aria-label={`Cancel the build of ${name}`}
                          >
                            {b.cancelled ? "Cancelling…" : "Cancel"}
                          </button>
                        ) : null}
                      </div>
                    </td>
                  </tr>
                );
              })}
              {buildRows.length === 0 ? (
                <tr>
                  <td colSpan={4} className="empty" data-testid="kit-builds-empty">
                    There are no kit builds.
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
        {builds.selected ? (
          <BuildOutput
            title={cleanText(buildTitle(selectedBuild?.request), Limits.path) || builds.selected}
            info={selectedBuild}
            log={builds.log}
            error={builds.logError}
            onClose={builds.hideLog}
          />
        ) : null}
      </section>

      {dialog?.kind === "pull" ? (
        <KitPullDialog
          onClose={() => setDialog(null)}
          onStarted={(op, ref) => {
            setDialog(null);
            void track({ id: op.id, kind: "pull", ref, sandbox: "", progress: op.progress ?? "", cancelling: false, known: [] });
          }}
        />
      ) : null}
      {dialog?.kind === "build" ? (
        <KitBuildDialog
          onClose={() => setDialog(null)}
          onStarted={(id, req) => {
            setDialog(null);
            builds.started(id, req);
          }}
        />
      ) : null}
      {dialog?.kind === "inspect" ? (
        <KitInspectDialog
          initial={dialog.initial}
          onClose={() => setDialog(null)}
          onInspect={(list) => {
            setDialog(null);
            void runInspect(list, []);
          }}
        />
      ) : null}
      {dialog?.kind === "remove" ? (
        <ConfirmDialog
          title="Remove the kit"
          confirmLabel="Remove"
          danger
          onConfirm={() => void run("Cannot remove the kit", KitService.Remove(dialog.kit.id), `Removed the kit ${dialog.kit.ref}.`)}
          onCancel={() => setDialog(null)}
        >
          <p>
            Remove the kit{" "}
            <span className="mono">
              <Untrusted value={dialog.kit.ref} max={Limits.path} />
            </span>{" "}
            from this computer? You can pull or build it again later.
          </p>
        </ConfirmDialog>
      ) : null}
      {dialog?.kind === "grant" && inspect?.result ? (
        <ConfirmDialog title="Store a grant" confirmLabel="Store the grant" onConfirm={() => void grant()} onCancel={() => setDialog(null)}>
          <p>
            Store a grant for {plural(inspect.kits.length, "kit", "kits")}? Sandboxes with these kits and arguments then get the shown permissions and do
            not ask for an approval.
          </p>
          {inspect.off.length > 0 ? (
            <p>
              Turned off: <Untrusted value={inspect.off.map(shortType).join(", ")} max={Limits.message} className="mono" />
            </p>
          ) : null}
        </ConfirmDialog>
      ) : null}
      {dialog?.kind === "revoke" ? (
        <ConfirmDialog
          title="Revoke the grant"
          confirmLabel="Revoke"
          danger
          onConfirm={() => void run("Cannot revoke the grant", KitService.Revoke(dialog.grant.id), "Revoked the grant.")}
          onCancel={() => setDialog(null)}
        >
          <p>
            Revoke the grant for{" "}
            <span className="mono">
              <Untrusted value={dialog.grant.identity} max={Limits.path} />
            </span>
            ? The next sandbox with these kits asks for an approval again. Running sandboxes keep their permissions.
          </p>
        </ConfirmDialog>
      ) : null}
      {dialog?.kind === "volume" ? (
        <ConfirmDialog
          title="Remove the volume"
          confirmLabel="Remove"
          danger
          onConfirm={() =>
            void run(
              "Cannot remove the volume",
              KitService.RemoveVolume(dialog.volume.name, dialog.volume.sandbox),
              `Removed the volume ${dialog.volume.name} of ${dialog.volume.sandbox}.`,
            )
          }
          onCancel={() => setDialog(null)}
        >
          <p>
            Remove the volume <Untrusted value={dialog.volume.name} max={64} className="mono" /> of the sandbox{" "}
            <Untrusted value={dialog.volume.sandbox} max={Limits.short} /> and all its data? You cannot undo this.
          </p>
        </ConfirmDialog>
      ) : null}
      {dialog?.kind === "mount" ? (
        <ConfirmDialog
          title="Remove the host folder"
          confirmLabel="Remove"
          danger
          onConfirm={() => void run("Cannot remove the host folder", KitService.RemoveHostMount(dialog.mount.id), "Removed the host folder.")}
          onCancel={() => setDialog(null)}
        >
          <p>
            Remove the host folder{" "}
            <span className="mono">
              <Untrusted value={dialog.mount.host_path} max={Limits.path} />
            </span>{" "}
            and its content? You cannot undo this.
          </p>
        </ConfirmDialog>
      ) : null}
    </Page>
  );
}
