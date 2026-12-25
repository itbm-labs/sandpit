// useRules loads the network rules that apply to a sandbox, so that a row of
// the log can tell what the policy does with its host now.

import { useCall } from "../../lib/call.ts";
import { type api, NetworkService } from "../../lib/services.ts";

/** Rules are the rules of the user, for one sandbox and for all sandboxes. */
export interface Rules {
  /** list is empty until the rules loaded. */
  list: readonly api.PolicyRule[];
  reload: () => void;
}

const none: readonly api.PolicyRule[] = [];

export function useRules(sandbox: Pick<api.Sandbox, "id">): Rules {
  // The rules of another sandbox have no effect here: exactRule leaves them out.
  const r = useCall(() => NetworkService.Rules("", false), [sandbox.id]);
  return { list: r.data ?? none, reload: r.reload };
}
