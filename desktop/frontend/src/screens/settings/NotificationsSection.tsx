// The Notifications part of the Settings screen: the keys
// notifications.events, notifications.desktop and notifications.terminal of
// settings.yaml. They apply to the app, to the daemon and to the terminals.
// The App part turns off only the notifications of the app.

import { useId } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { href } from "../../lib/router.ts";
import type { api } from "../../lib/services.ts";
import { isFixed, useSettingKeys } from "./keys.ts";
import { registerSection } from "./sections.ts";

/** NotifyEvents are the events, in the order of the daemon (config.NotifyEvents). */
export const NotifyEvents: ReadonlyArray<{ value: string; label: string; help?: string }> = [
  { value: "waiting-permission", label: "An agent waits for your permission" },
  { value: "waiting-input", label: "An agent waits for your answer" },
  { value: "finished", label: "An agent finished its task", help: "Also the end of a task with more than one sandbox." },
  { value: "failed", label: "An agent failed", help: "Also a task with no attempt that succeeded." },
  { value: "approval", label: "A request of a sandbox waits for your approval" },
  { value: "idle", label: "An agent has no task", help: "This state is often a guess." },
];

/** eventsOf returns the events of the setting. An event that this app does not know stays in the list. */
export function eventsOf(s: api.Setting | undefined): string[] {
  return (s?.text ?? "").split("\n").filter(Boolean);
}

/** toggleEvent returns the value of the setting after a click on an event. */
export function toggleEvent(events: readonly string[], event: string, on: boolean): string[] {
  const next = events.filter((e) => e !== event);
  if (on) {
    next.push(event);
  }
  return next.length > 0 ? next : ["[]"];
}

const places: ReadonlyArray<{ key: string; label: string; options: ReadonlyArray<{ value: string; label: string }> }> = [
  {
    key: "notifications.desktop",
    label: "On the desktop",
    options: [
      { value: "auto", label: "On" },
      { value: "off", label: "Off" },
    ],
  },
  {
    key: "notifications.terminal",
    label: "In a terminal that is attached to the agent",
    options: [
      { value: "auto", label: "Only when no desktop shows them" },
      { value: "on", label: "Always" },
      { value: "off", label: "Never" },
    ],
  },
];

export function NotificationsSection() {
  const ids = useId();
  const keys = useSettingKeys();
  const setting = keys.find("notifications.events");
  const events = eventsOf(setting);
  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-notifications">
      <h2 id={`${ids}-title`}>Notifications</h2>
      {keys.offline ? (
        <p className="note warn">The daemon does not run. Start it in the Daemon part to select the events.</p>
      ) : (
        <>
          <p className="muted">
            Select when Sandpit tells you something. To turn off only the notifications of this app, use the <a href={href("/settings/app")}>App</a> part.
          </p>
          <ErrorNote error={keys.loadError} title="Cannot read the settings" />
          <ErrorNote error={keys.error} title="Cannot save the settings" />
          {setting ? (
            <div className="settings-form">
              <fieldset className="settings-choice" disabled={keys.saving || isFixed(setting)}>
                <legend>Tell me when</legend>
                {NotifyEvents.map((e) => (
                  <label key={e.value} className="check">
                    <input
                      type="checkbox"
                      checked={events.includes(e.value)}
                      onChange={(ev) => void keys.save([{ key: setting.key, values: toggleEvent(events, e.value, ev.target.checked) }])}
                      data-testid={`notify-${e.value}`}
                    />
                    <span>
                      {e.label}
                      {e.help ? <span className="muted"> {e.help}</span> : null}
                    </span>
                  </label>
                ))}
              </fieldset>
              {places.map((p) => {
                const s = keys.find(p.key);
                return s ? (
                  <Field key={p.key} id={`${ids}-${p.key}`} label={p.label}>
                    {(c) => (
                      <select {...c} className="input settings-medium" value={s.text} disabled={keys.saving || isFixed(s)} onChange={(ev) => void keys.save([{ key: p.key, values: [ev.target.value] }])} data-testid={p.key}>
                        {p.options.map((o) => (
                          <option key={o.value} value={o.value}>
                            {o.label}
                          </option>
                        ))}
                      </select>
                    )}
                  </Field>
                ) : null;
              })}
              {isFixed(setting) ? <p className="help">Your organisation sets these values.</p> : <p className="help">A change applies at once.</p>}
            </div>
          ) : !keys.loadError ? (
            <p className="muted">{keys.list ? "This version of the daemon does not have these settings. Update the daemon." : "Loading the settings…"}</p>
          ) : null}
        </>
      )}
    </section>
  );
}

registerSection({ id: "notifications", title: "Notifications", order: 35, component: NotificationsSection });
