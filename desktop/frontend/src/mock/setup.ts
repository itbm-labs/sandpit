// The setup of Vitest: each test starts with the demo data of the mock,
// operations that end at once, and no listeners of an earlier test. A test
// file in the node environment has no window and needs none of this.

import { configure } from "@testing-library/dom";
import { cleanup } from "@testing-library/react";
import { afterEach, beforeEach } from "vitest";
import { stopDaemonWatch } from "../lib/daemon.ts";
import { stopEvents } from "../lib/events.ts";
import { stopJobs } from "../lib/jobs.ts";
import { clearToasts } from "../lib/toasts.ts";
import { resetListView } from "../screens/sandboxes/list.ts";
import { resetMock } from "./index.ts";
import { Events } from "./runtime.ts";

const browser = typeof window !== "undefined";

// waitFor and findBy return as soon as the page has the text that a test
// waits for. React runs the effects of that update (useEffect) in a later
// task, so without this, a test on a computer with a high load can check a
// result of an effect before the effect runs. The scheduler of React uses
// setImmediate. Three turns also cover an effect that causes an update with
// its own effects.
const immediate = setImmediate;
configure((old) => ({
  // The default of one second is too short for the first load of a screen
  // on such a computer. Only a test that fails waits for all of this time.
  asyncUtilTimeout: 5000,
  asyncWrapper: (cb) =>
    old.asyncWrapper(async () => {
      const r = await cb();
      for (let i = 0; i < 3; i++) {
        await new Promise<void>((resolve) => {
          immediate(resolve);
        });
      }
      return r;
    }),
}));

beforeEach(() => {
  if (!browser) {
    return;
  }
  resetMock("demo", { opDelay: 0 });
  window.location.hash = "";
});

afterEach(() => {
  if (!browser) {
    return;
  }
  cleanup();
  stopEvents();
  stopDaemonWatch();
  stopJobs();
  clearToasts();
  resetListView();
  Events.OffAll();
});
