// <PortState> shows the state of a published port.

import { Untrusted } from "../../components/Untrusted.tsx";

/** portStates are the labels and badge styles of the states of a port. */
const portStates: Record<string, { label: string; style: string }> = {
  listening: { label: "Listening", style: "ok" },
  stopped: { label: "Stopped", style: "" },
  failed: { label: "Failed", style: "bad" },
};

export function PortState({ state }: { state: unknown }) {
  const s = typeof state === "string" ? state : "";
  const known = Object.hasOwn(portStates, s) ? portStates[s] : null;
  return (
    <span className={`badge ${known ? known.style : ""}`} data-state={known ? s : "unknown"}>
      {known ? known.label : <Untrusted value={s} max={20} empty="Unknown" />}
    </span>
  );
}
