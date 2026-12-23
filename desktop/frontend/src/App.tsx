// The shell of the app: the sidebar, the daemon banner and the screen of
// the route. The approval window route has no sidebar.

import { useEffect, useState } from "react";
import { DaemonBanner } from "./components/DaemonBanner.tsx";
import { Nav } from "./components/Nav.tsx";
import { currentPath, navigate, useRoutePath } from "./lib/router.ts";
import { AppService } from "./lib/services.ts";
import { defaultPath, resolve, RouteView } from "./routes.tsx";

export function App() {
  const path = useRoutePath();
  const [appVersion, setAppVersion] = useState("");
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
  if (r?.route.bare) {
    return (
      <main className="bare">
        <RouteView path={path} />
      </main>
    );
  }
  return (
    <div className="shell">
      <Nav active={r?.route ?? null} appVersion={appVersion} />
      <main className="main">
        <DaemonBanner />
        {path === "/" ? null : <RouteView path={path} />}
      </main>
    </div>
  );
}
