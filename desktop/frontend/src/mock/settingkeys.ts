// The settings of settings.yaml that the app changes: SystemService.Settings
// and ChangeSettings.

import type { api } from "../lib/services.ts";
import { MockError } from "./runtime.ts";

/** demoSettingKeys returns the settings with their defaults. */
export function demoSettingKeys(): api.Setting[] {
  const add = (key: string, type: string, text: string): api.Setting => ({
    key,
    type,
    text,
    applies: "at once",
    default: text,
    default_summary: text,
    description: "",
    host_only: false,
    source: "default" as api.SettingSource,
    summary: text,
    value: text,
  });
  return [
    add("history.keep", "true or false", "true"),
    add("history.max_size", "size", "1GiB"),
    add("history.max_age", "duration", "720h"),
    add("notifications.desktop", "text", "auto"),
    add("notifications.terminal", "text", "auto"),
    add("notifications.events", "list", "waiting-permission\nwaiting-input\nfinished\nfailed\napproval"),
  ];
}

/** changeSettingKeys sets values, with the checks of the daemon that the tests need. */
export function changeSettingKeys(list: api.Setting[], set: readonly api.SettingValue[]): api.Setting[] {
  for (const v of set) {
    const text = (v.values ?? []).join("\n");
    if (v.key === "history.max_size" && !/^(0|\d+(\.\d+)?([KMGT]i?B?|B)?)$/i.test(text)) {
      throw new MockError("invalid_argument", `history.max_size: "${text}" is not a size`, "Use for example 500MiB or 2GiB.");
    }
    if (v.key === "history.max_age" && !/^(0|(\d+(\.\d+)?(ms|s|m|h))+)$/.test(text)) {
      throw new MockError("invalid_argument", `history.max_age: "${text}" is not a duration`, "Use for example 90m or 24h.");
    }
  }
  return list.map((s) => {
    const v = set.find((x) => x.key === s.key);
    const text = (v?.values ?? []).join("\n");
    return v ? { ...s, text: text === "[]" ? "" : text, source: "file" as api.SettingSource } : s;
  });
}
