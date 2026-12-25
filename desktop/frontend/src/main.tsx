// The entry of the front end. A mock build (vite --mode mock) first
// installs the mock services; the build of the app never contains them.

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./components/app.css";
import { App } from "./App.tsx";
import { startDaemonWatch } from "./lib/daemon.ts";
import { startEvents } from "./lib/events.ts";
import { startJobs } from "./lib/jobs.ts";
import { startTheme } from "./lib/theme.ts";

async function main(): Promise<void> {
  if (import.meta.env.MODE === "mock") {
    const mock = await import("./mock/index.ts");
    mock.installMock();
  }
  startTheme();
  startEvents();
  startDaemonWatch();
  startJobs();
  const root = document.getElementById("root");
  if (!root) {
    throw new Error("the page has no root element");
  }
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
}

void main();
