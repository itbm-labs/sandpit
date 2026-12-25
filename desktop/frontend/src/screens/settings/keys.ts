// The settings of settings.yaml that the parts History and Notifications
// change (SystemService.Settings and ChangeSettings), and the forms of their
// values.

import { useCallback, useEffect, useRef, useState } from "react";
import { attempt } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { type api, SystemService } from "../../lib/services.ts";

/** SettingKeys are the settings of the daemon with the calls that load and change them. */
export interface SettingKeys {
  /** offline tells that the daemon does not run. */
  offline: boolean;
  /** find returns a setting, or undefined when the daemon does not have it. */
  find: (key: string) => api.Setting | undefined;
  /** list is null until the daemon answered. */
  list: api.Setting[] | null;
  loadError: AppError | null;
  error: AppError | null;
  saving: boolean;
  /** save changes settings, and tells if it worked. */
  save: (set: api.SettingValue[]) => Promise<boolean>;
}

/** useSettingKeys loads the settings when the part shows. */
export function useSettingKeys(): SettingKeys {
  const daemon = useDaemon();
  const offline = daemon.known && !daemon.connected;
  const [list, setList] = useState<api.Setting[] | null>(null);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    if (!offline) {
      void attempt(SystemService.Settings()).then((r) => {
        if (live.current) {
          setLoadError(r.error ?? null);
          setList(r.value ?? null);
        }
      });
    }
    return () => {
      live.current = false;
    };
  }, [offline]);
  const save = useCallback(async (set: api.SettingValue[]) => {
    setSaving(true);
    setError(null);
    const r = await attempt(SystemService.ChangeSettings(set));
    if (!live.current) {
      return false;
    }
    setSaving(false);
    setError(r.error ?? null);
    if (r.value) {
      setList(r.value);
    }
    return !r.error;
  }, []);
  const find = useCallback((key: string) => list?.find((s) => s.key === key), [list]);
  return { offline, find, list, loadError, error, saving, save };
}

/** isFixed tells if the organisation policy sets the value: a change has no effect. */
export function isFixed(s: api.Setting | undefined): boolean {
  return s?.source === ("organisation" as api.SettingSource);
}

const units: Readonly<Record<string, number>> = { ms: 1 / 3_600_000, s: 1 / 3600, m: 1 / 60, h: 1 };

/** daysText returns a duration such as "720h" in days, for example "30". A text that is not a duration comes back with no change. */
export function daysText(duration: string): string {
  if (duration === "0" || duration === "0s") {
    return "0";
  }
  if (!/^(\d+(\.\d+)?(ms|s|m|h))+$/.test(duration)) {
    return duration;
  }
  let hours = 0;
  for (const m of duration.matchAll(/(\d+(?:\.\d+)?)(ms|s|m|h)/g)) {
    hours += Number(m[1]) * units[m[2]];
  }
  return String(Math.round((hours / 24) * 100) / 100);
}

/** daysValue returns the duration of a number of days, or null for another text. */
export function daysValue(text: string): string | null {
  const t = text.trim();
  if (!/^\d{1,5}(\.\d{1,2})?$/.test(t)) {
    return null;
  }
  const minutes = Math.round(Number(t) * 24 * 60);
  return minutes === 0 ? "0" : minutes % 60 === 0 ? `${minutes / 60}h` : `${minutes}m`;
}

/** sizeValue returns a size for the daemon such as "2GiB", or null for another text. A number with no unit is in GiB. */
export function sizeValue(text: string): string | null {
  const m = /^(\d{1,9}(?:\.\d{1,3})?)\s*([kmgt]i?b?|b)?$/i.exec(text.trim());
  if (!m) {
    return null;
  }
  return Number(m[1]) === 0 ? "0" : m[1] + (m[2] ?? "GiB");
}
