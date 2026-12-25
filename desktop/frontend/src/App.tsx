// The shell of the app: the sidebar, the screen of the route, the keyboard
// shortcuts, and the messages about the jobs. The approval window route has
// no sidebar and no shortcuts.
//
// While the daemon does not answer, a page with a Start button takes the
// place of the screen (NoDaemon.tsx). Two screens stay, with a banner over
// them: the settings, which start and check the daemon, and the screen that
// showed when the daemon went away, so that the user can still read it.

import { useEffect, useRef, useState } from "react";
import { DaemonBanner } from "./components/DaemonBanner.tsx";
import { JobWatch } from "./components/JobWatch.tsx";
import { Nav } from "./components/Nav.tsx";
import { NoDaemon } from "./components/NoDaemon.tsx";
import { type Panel, Shortcuts } from "./components/Shortcuts.tsx";
import { Toasts } from "./components/Toasts.tsx";
import { useDaemon } from "./lib/daemon.ts";
import { currentPath, navigate, useRoutePath } from "./lib/router.ts";
import { AppService } from "./lib/services.ts";
import { defaultPath, resolve, RouteView } from "./routes.tsx";

export function App() {
  const path = useRoutePath();
  const [appVersion, setAppVersion] = useState("");
  const [panel, setPanel] = useState<Panel>(null);
  useEffect(() => {
    // The hash can change after the render and before this effect, for
    // example when the Go side shows a route at the start. Keep that
    // route: go to the default route only when the route is still "/".
    if (path === "/" && currentPath() === "/") {
      navigate(defaultPath, { replace: true });
    }
  }, [path]);
  useEffect(() => {
    AppService.Version().then(
      (v) => setAppVersion(v?.version ?? ""),
      () => setAppVersion(""),
    );
  }, []);
  const r = resolve(path);
  const daemon = useDaemon();
  // loaded is the screen that showed while the daemon answered.
  const loaded = useRef("");
  const screen = r ? `${r.route.screen} ${r.params.id ?? ""}` : "";
  useEffect(() => {
    if (daemon.connected) {
      loaded.current = screen;
    } else if (loaded.current !== screen) {
      loaded.current = "";
    }
  }, [daemon.connected, screen]);
  const down = daemon.known && !daemon.connected && r !== null && r.route.screen !== "settings" && loaded.current !== screen;
  if (r?.route.bare) {
    return (
      <main className="bare">
        <RouteView path={path} />
      </main>
    );
  }
  return (
    <div className="shell">
      <Nav active={r?.route ?? null} appVersion={appVersion} onFind={() => setPanel("palette")} onHelp={() => setPanel("help")} />
      <main className="main" tabIndex={-1}>
        {down ? (
          <NoDaemon />
        ) : (
          <>
            <DaemonBanner />
            {path === "/" ? null : <RouteView path={path} />}
          </>
        )}
      </main>
      <Shortcuts panel={panel} onPanel={setPanel} />
      <JobWatch />
      <Toasts />
    </div>
  );
}
