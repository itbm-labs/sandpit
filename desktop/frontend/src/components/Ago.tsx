// <Ago> shows how long ago a time was, for example "5 min ago", and counts
// on while it shows. The tooltip has the full time.

import { useEffect, useState } from "react";
import { formatAgo, formatTime } from "../lib/format.ts";

/** Minute is the time in which the text shows the seconds in milliseconds. */
const Minute = 60_000;

/** SlowStep is the time between two changes of a text with minutes, hours or days. */
const SlowStep = 20_000;

export interface AgoProps {
  value: string | null | undefined;
  /** empty shows when there is no valid time. */
  empty?: string;
  /** bare shows only the length of the time, for example "5 min". */
  bare?: boolean;
}

export function Ago({ value, empty = "-", bare = false }: AgoProps) {
  const [now, setNow] = useState(() => Date.now());
  const time = value ? Date.parse(value) : NaN;
  const known = Number.isFinite(time);
  const step = now - time < Minute ? 1000 : SlowStep;
  useEffect(() => {
    if (!known) {
      return;
    }
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), step);
    return () => clearInterval(timer);
  }, [known, time, step]);
  // A new time can be later than the last count.
  const text = known ? formatAgo(value, Math.max(now, time)) : "";
  return text ? (
    <span className="nowrap" title={formatTime(value, true)}>
      {bare ? text.replace(/ ago$/, "") : text}
    </span>
  ) : (
    <span className="muted">{empty}</span>
  );
}
