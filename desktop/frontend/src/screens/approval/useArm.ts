// useArm keeps the buttons of an approval disabled for a short time
// (ArmDelay) after the window shows, after the page becomes visible, and
// after the key changes: the top item of the window, or the list of the
// Approvals view. So a click that the user meant for another window, or
// for an item that has just gone away, does not answer a request.

import { useEffect, useState } from "react";
import { ArmDelay } from "./model.ts";

export function useArm(key: string, delay: number = ArmDelay): boolean {
  // armedKey is the key whose delay has ended. A new key is not armed in
  // the same render, so the buttons of a new top item never show enabled.
  const [armedKey, setArmedKey] = useState<string | null>(null);
  const [visibleTick, setVisibleTick] = useState(0);
  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") {
        setVisibleTick((t) => t + 1);
      }
    };
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("focus", onVisible);
    return () => {
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("focus", onVisible);
    };
  }, []);
  const fullKey = `${visibleTick}\n${key}`;
  useEffect(() => {
    const t = setTimeout(() => setArmedKey(fullKey), delay);
    return () => clearTimeout(t);
  }, [fullKey, delay]);
  return armedKey === fullKey;
}
