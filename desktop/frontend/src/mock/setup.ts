// The setup of Vitest: each test starts with the demo data of the mock,
// operations that end at once, and no listeners of an earlier test. A test
// file in the node environment has no window and needs none of this.

import { cleanup } from "@testing-library/react";
import { afterEach, beforeEach } from "vitest";
import { stopDaemonWatch } from "../lib/daemon.ts";
import { stopEvents } from "../lib/events.ts";
import { resetMock } from "./index.ts";
import { Events } from "./runtime.ts";

const browser = typeof window !== "undefined";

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
  Events.OffAll();
});
