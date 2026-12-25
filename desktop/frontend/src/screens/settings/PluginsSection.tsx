// The Plug-ins part of the Settings screen: the driver plug-ins of the
// daemon, with their programs, SHA-256 sums, states and capabilities. A
// driver plug-in is a program that gives the daemon one more backend. The
// daemon settings add the plug-ins, so this part only shows them. All text
// from the daemon shows through <Untrusted>.

import { useCallback, useEffect, useId, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { type api, SystemService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { PluginStateText, stateText } from "./model.ts";
import { registerSection } from "./sections.ts";

function PluginRow({ plugin }: { plugin: api.DriverPlugin }) {
  const st = stateText(PluginStateText, plugin.state);
  const caps = plugin.capabilities ?? [];
  return (
    <tr data-testid="plugin-row" data-name={cleanText(plugin.name, 64)} data-state={cleanText(plugin.state, 32)}>
      <td>
        <span className="mono nowrap">
          <Untrusted value={plugin.name} max={64} />
        </span>
      </td>
      <td>
        <span className={`badge ${st.badge}`} data-testid="plugin-state">
          <Untrusted value={st.label} max={32} />
        </span>
        {plugin.error ? (
          <div className="muted" data-testid="plugin-error">
            <Untrusted value={plugin.error} max={Limits.message} />
          </div>
        ) : null}
      </td>
      <td>
        <span className="cell-wrap plugin-path mono" title={cleanText(plugin.path, Limits.path)}>
          <Untrusted value={plugin.path} max={Limits.path} />
        </span>
      </td>
      <td>
        <span className="cell-clip narrow mono">
          <Untrusted value={plugin.sha256} max={80} />
        </span>
      </td>
      <td>
        {caps.length > 0 ? (
          <span className="plugin-caps">
            {caps.map((c, i) => (
              <span className="badge" key={`${i}-${c}`}>
                <Untrusted value={c} max={64} />
              </span>
            ))}
          </span>
        ) : (
          <span className="muted">None</span>
        )}
      </td>
    </tr>
  );
}

export function PluginsSection() {
  const ids = useId();
  const daemon = useDaemon();
  const [plugins, setPlugins] = useState<api.DriverPlugin[] | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const r = await attempt(SystemService.Plugins());
    if (!live.current) {
      return;
    }
    setPlugins(r.value ?? null);
    setError(r.error ?? null);
  }, []);

  useEffect(() => {
    void load();
  }, [load, daemon.connected]);

  const list = plugins ?? [];
  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-plugins">
      <h2 id={`${ids}-title`}>Plug-ins</h2>
      <p className="muted">
        A driver plug-in is a program that gives the daemon one more backend for sandboxes. The setting drivers.plugins of the daemon adds a
        plug-in with the SHA-256 sum of its program. The daemon starts the plug-ins when it starts. The app cannot add or change a plug-in.
      </p>
      <div className="toolbar settings-buttons">
        <button type="button" className="btn small" onClick={() => void load()} data-testid="plugins-refresh">
          Refresh
        </button>
      </div>
      {error ? (
        <ErrorNote error={error} title="Cannot list the plug-ins" />
      ) : (
        <div className="table-wrap">
          <table className="table" data-mid="4" data-testid="plugins-table">
            <thead>
              <tr>
                <th scope="col">Backend</th>
                <th scope="col">State</th>
                <th scope="col">Program</th>
                <th scope="col">SHA-256</th>
                <th scope="col">Capabilities</th>
              </tr>
            </thead>
            <tbody>
              {list.map((p) => (
                <PluginRow key={p.name} plugin={p} />
              ))}
              {list.length === 0 ? (
                <tr>
                  <td colSpan={5} className="empty" data-testid="plugins-empty">
                    {plugins ? "The daemon has no driver plug-ins." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      )}
      <p className="muted settings-table-note">
        A plug-in that failed or that is off starts again only when the daemon starts again. Your organisation can turn the plug-ins off.
      </p>
    </section>
  );
}

registerSection({ id: "plugins", title: "Plug-ins", order: 25, component: PluginsSection });
