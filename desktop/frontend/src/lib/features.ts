// The functions of the daemon that an older daemon does not have
// (pkg/api/features.go).

import { useEffect, useState } from "react";
import { SystemService } from "./services.ts";

/** FeatureBaseTemplates: the daemon takes the short names of the base templates. */
export const FeatureBaseTemplates = "base-templates";

/** FeatureAgentConfig: a sandbox can get a copy of the user's own configuration of its agent. */
export const FeatureAgentConfig = "agent-config";

/** FeaturePackageCaches: a new sandbox can have package caches that sandboxes share. */
export const FeaturePackageCaches = "package-caches";

/**
 * useFeature tells if the daemon has a function. It is false until the daemon
 * answers, and with a daemon that does not tell its functions.
 */
export function useFeature(name: string): boolean {
  const [has, setHas] = useState(false);
  useEffect(() => {
    let live = true;
    const p = SystemService.Info();
    p.then(
      (info) => {
        if (live) {
          setHas((info?.features ?? []).includes(name));
        }
      },
      () => undefined,
    );
    return () => {
      live = false;
      p.cancel();
    };
  }, [name]);
  return has;
}
