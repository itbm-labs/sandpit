// useBuilds keeps the list of the builds of a build service and the
// output of one build: the kept lines of BuildLog, joined with the lines
// of the build events, with no line twice. The Kits screen uses it for the
// kit builds ("sandpit:kit-build").

import { Events } from "@wailsio/runtime";
import { useCallback, useEffect, useRef, useState } from "react";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import type { BuildInfo, BuildLog, BuildRequest } from "../../lib/services.ts";
import { type BuildEventData, joinLines, logFrom, type LogView, parseBuildEvent } from "./model.ts";

/** BuildSource is the service of the builds. */
export interface BuildSource {
  /** event is the name of the Wails event with the output. */
  event: string;
  list: () => PromiseLike<BuildInfo[] | null>;
  log: (id: string) => PromiseLike<BuildLog | null>;
  cancel: (id: string) => PromiseLike<void>;
}

export interface Builds {
  builds: BuildInfo[];
  /** selected is the ID of the build whose output shows, or "". */
  selected: string;
  log: LogView | null;
  logError: AppError | null;
  showLog: (id: string) => Promise<void>;
  hideLog: () => void;
  /** started adds a build that this window started, and shows its output. */
  started: (id: string, req: BuildRequest) => void;
  /** cancel cancels a build. It returns the error of the call, or null. */
  cancel: (b: BuildInfo) => Promise<AppError | null>;
}

interface Target {
  id: string;
  loading: boolean;
  buffer: BuildEventData[];
}

/** useBuilds follows the builds of src. onSucceeded runs when a build ends with no error. */
export function useBuilds(src: BuildSource, onSucceeded: () => void): Builds {
  const [builds, setBuilds] = useState<BuildInfo[]>([]);
  const [selected, setSelected] = useState("");
  const [log, setLog] = useState<LogView | null>(null);
  const [logError, setLogError] = useState<AppError | null>(null);
  const target = useRef<Target | null>(null);
  const buildsRef = useRef<BuildInfo[]>([]);
  const srcRef = useRef(src);
  const doneRef = useRef(onSucceeded);
  const live = useRef(true);
  useEffect(() => {
    srcRef.current = src;
    doneRef.current = onSucceeded;
  });
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  useEffect(() => {
    buildsRef.current = builds;
  }, [builds]);

  const load = useCallback(async () => {
    const r = await attempt(srcRef.current.list());
    if (live.current && r.value) {
      const fresh = r.value;
      // An answer can come after the event of the end of a build: a build
      // that ended stays ended.
      setBuilds((list) =>
        fresh.map((b) => {
          const old = list.find((x) => x.id === b.id);
          return old?.done && !b.done ? { ...b, done: true, exit_code: old.exit_code, error: old.error, cancelled: old.cancelled } : b;
        }),
      );
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const event = src.event;
  useEffect(() => {
    const off = Events.On(event, (ev: { data: unknown }) => {
      const be = parseBuildEvent(ev.data);
      if (!be) {
        return;
      }
      if (be.done) {
        setBuilds((list) => list.map((b) => (b.id === be.id ? { ...b, done: true, exit_code: be.exitCode, error: be.error } : b)));
      }
      if (be.done || !buildsRef.current.some((b) => b.id === be.id)) {
        void load();
      }
      const t = target.current;
      if (t && t.id === be.id) {
        if (t.loading) {
          t.buffer.push(be);
        } else {
          setLog((prev) => (prev && prev.id === be.id ? joinLines(prev, be) : prev));
        }
      }
      if (be.done && be.exitCode === 0 && !be.error) {
        doneRef.current();
      }
    });
    return () => {
      off();
    };
  }, [event, load]);

  const showLog = useCallback(async (id: string) => {
    const t: Target = { id, loading: true, buffer: [] };
    target.current = t;
    setSelected(id);
    setLog(null);
    setLogError(null);
    const r = await attempt(srcRef.current.log(id));
    if (!live.current || target.current !== t) {
      return;
    }
    t.loading = false;
    if (r.error || !r.value) {
      setLogError(r.error ?? { code: "not_found", message: "The app has no output of this build.", hint: "" });
      return;
    }
    const info = r.value.info;
    setBuilds((list) => list.map((b) => (b.id === id ? { ...b, ...info, cancelled: b.cancelled || info.cancelled } : b)));
    let v = logFrom(id, r.value.lines, r.value.dropped);
    for (const ev of t.buffer) {
      v = joinLines(v, ev);
    }
    t.buffer = [];
    setLog(v);
  }, []);

  const hideLog = useCallback(() => {
    target.current = null;
    setSelected("");
    setLog(null);
    setLogError(null);
  }, []);

  const started = useCallback(
    (id: string, req: BuildRequest) => {
      setBuilds((list) =>
        list.some((b) => b.id === id) ? list : [...list, { id, request: req, started_at: new Date().toISOString(), done: false, exit_code: 0, cancelled: false }],
      );
      void showLog(id);
    },
    [showLog],
  );

  const cancel = useCallback(
    async (b: BuildInfo) => {
      setBuilds((list) => list.map((x) => (x.id === b.id ? { ...x, cancelled: true } : x)));
      const r = await attempt(srcRef.current.cancel(b.id));
      if (r.error) {
        void load();
        return r.error;
      }
      return null;
    },
    [load],
  );

  return { builds, selected, log, logError, showLog, hideLog, started, cancel };
}
