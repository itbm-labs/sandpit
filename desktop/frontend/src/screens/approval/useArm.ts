// useArm keeps the buttons of an item disabled for a short time (ArmDelay)
// after the window shows, after the page becomes visible, and after the key
// changes. The key of a card has what decides its place on the screen: its
// own item and the items before it. So a click that the user meant for
// another window, or for a card that has just gone away, does not answer a
// request. A new item after a card does not change the key, so the user can
// answer while more requests come.
//
// The focus of the window does not start the time again. The user can read
// a visible window that has no focus, and the click that answers then also
// gives the focus: the window must take this first click.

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
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, []);
  const fullKey = `${visibleTick}\n${key}`;
  useEffect(() => {
    const t = setTimeout(() => setArmedKey(fullKey), delay);
    return () => clearTimeout(t);
  }, [fullKey, delay]);
  return armedKey === fullKey;
}
