// The routes of the app, for all screens. Each screen is the default
// export of src/screens/<screen>/index.tsx, and gets ScreenProps. A
// screen loads when the user first opens it. A route whose screen file
// does not exist shows <NotAvailable>, so a new screen needs only its new
// files: this list already has its route.
//
// Routes (the part of the URL after "#"):
//
//	/sandboxes                  Sandboxes: the list (screen "sandboxes")
//	/sandboxes/:id              Sandbox detail (screen "sandbox")
//	/sandboxes/:id/:tab         Sandbox detail tab: terminal, overview, display, network, diff, checkpoints, logs or settings
//	/jobs/:job                  A job that makes a sandbox (screen "job")
//	/tasks                      Tasks: the list
//	/tasks/:id                  A task: the comparison of its attempts
//	/tasks/:id/:attempt/:view   An attempt: changes, output or check
//	/history                    Saved conversations: the list
//	/history/:id                A saved conversation
//	/usage                      Tokens, cost and budgets
//	/usage/:sandbox             Tokens, cost and budget of one sandbox
//	/policy                     Network policy
//	/approvals                  Approvals that wait (main window)
//	/secrets                    Secrets
//	/mcp                        MCP servers (also /secrets/mcp, the route of older versions)
//	/templates                  Templates
//	/kits                       Kits (also /templates/kits, the route of older versions)
//	/templates/jobs/:job        A job that makes a template (screen "job")
//	/settings                   Settings
//	/settings/:section          Settings part, for example updates
//	/approval                   The approval window (no sidebar)

import { type ComponentType, lazy, type LazyExoticComponent, Suspense } from "react";
import { NotAvailable, NotFound } from "./components/NotAvailable.tsx";
import { ScreenBoundary } from "./components/ScreenBoundary.tsx";
import { matchPath, type Params } from "./lib/router.ts";

/** Screen names: the folders in src/screens/. */
export const screenNames = [
  "sandboxes",
  "sandbox",
  "job",
  "tasks",
  "history",
  "usage",
  "policy",
  "approvals",
  "secrets",
  "mcp",
  "templates",
  "kits",
  "settings",
  "approval",
] as const;

export type ScreenName = (typeof screenNames)[number];

/** ScreenProps are the props of each screen. */
export interface ScreenProps {
  /** params are the decoded ":name" values of the route. */
  params: Params;
  /** path is the route path, for example "/sandboxes/sb-1/terminal". */
  path: string;
}

/** RouteDef is one route. */
export interface RouteDef {
  /** pattern is the route path with ":name" params. */
  pattern: string;
  screen: ScreenName;
  /** title is the name of the screen. */
  title: string;
  /** nav is the label in the sidebar. Routes with no label are not in it. */
  nav?: string;
  /** under is the screen in the sidebar that this route belongs to, when it is not its own screen. */
  under?: ScreenName;
  /** bare shows the screen with no sidebar and no banner. */
  bare?: boolean;
}

/** defaultPath is the route of an empty URL. */
export const defaultPath = "/sandboxes";

/** sandboxTabs are the tabs of the sandbox detail screen, in order. */
export const sandboxTabs = ["terminal", "overview", "display", "network", "diff", "checkpoints", "logs", "settings"] as const;

export type SandboxTab = (typeof sandboxTabs)[number];

export const routes: readonly RouteDef[] = [
  { pattern: "/sandboxes", screen: "sandboxes", title: "Sandboxes", nav: "Sandboxes" },
  { pattern: "/sandboxes/:id", screen: "sandbox", title: "Sandbox", under: "sandboxes" },
  { pattern: "/sandboxes/:id/:tab", screen: "sandbox", title: "Sandbox", under: "sandboxes" },
  { pattern: "/jobs/:job", screen: "job", title: "Job", under: "sandboxes" },
  { pattern: "/tasks", screen: "tasks", title: "Tasks", nav: "Tasks" },
  { pattern: "/tasks/:id", screen: "tasks", title: "Task" },
  { pattern: "/tasks/:id/:attempt", screen: "tasks", title: "Attempt" },
  { pattern: "/tasks/:id/:attempt/:view", screen: "tasks", title: "Attempt" },
  { pattern: "/history", screen: "history", title: "History", nav: "History" },
  { pattern: "/history/:id", screen: "history", title: "History" },
  { pattern: "/usage", screen: "usage", title: "Usage", nav: "Usage" },
  { pattern: "/usage/:sandbox", screen: "usage", title: "Usage" },
  { pattern: "/policy", screen: "policy", title: "Network policy", nav: "Network policy" },
  { pattern: "/approvals", screen: "approvals", title: "Approvals", nav: "Approvals" },
  { pattern: "/secrets", screen: "secrets", title: "Secrets", nav: "Secrets" },
  { pattern: "/mcp", screen: "mcp", title: "MCP servers", nav: "MCP servers" },
  { pattern: "/secrets/mcp", screen: "mcp", title: "MCP servers" },
  { pattern: "/templates", screen: "templates", title: "Templates", nav: "Templates" },
  { pattern: "/kits", screen: "kits", title: "Kits", nav: "Kits" },
  { pattern: "/templates/kits", screen: "kits", title: "Kits" },
  { pattern: "/templates/jobs/:job", screen: "job", title: "Job", under: "templates" },
  { pattern: "/settings", screen: "settings", title: "Settings", nav: "Settings" },
  { pattern: "/settings/:section", screen: "settings", title: "Settings" },
  { pattern: "/approval", screen: "approval", title: "Approval", bare: true },
];

/** navRoutes returns the routes of the sidebar, in order. */
export function navRoutes(): RouteDef[] {
  return routes.filter((r) => r.nav);
}

/** Resolved is a route that matches a path. */
export interface Resolved {
  route: RouteDef;
  params: Params;
}

/** resolve returns the route of a path, or null when no route matches. */
export function resolve(path: string): Resolved | null {
  for (const route of routes) {
    const params = matchPath(route.pattern, path);
    if (params) {
      return { route, params };
    }
  }
  return null;
}

type ScreenModule = { default: ComponentType<ScreenProps> };

// The screen files that exist in this build. Vite reads the folder at
// build time and makes one chunk for each screen.
const loaders = import.meta.glob<ScreenModule>("./screens/*/index.tsx");

/** hasScreen tells if the screen file exists in this build. */
export function hasScreen(name: ScreenName): boolean {
  return `./screens/${name}/index.tsx` in loaders;
}

const lazyScreens = new Map<ScreenName, LazyExoticComponent<ComponentType<ScreenProps>>>();

function screenComponent(name: ScreenName): LazyExoticComponent<ComponentType<ScreenProps>> | null {
  const load = loaders[`./screens/${name}/index.tsx`];
  if (!load) {
    return null;
  }
  let c = lazyScreens.get(name);
  if (!c) {
    c = lazy(load);
    lazyScreens.set(name, c);
  }
  return c;
}

/** RouteView shows the screen of a path. */
export function RouteView({ path }: { path: string }) {
  const r = resolve(path);
  if (!r) {
    return <NotFound />;
  }
  const Screen = screenComponent(r.route.screen);
  if (!Screen) {
    return <NotAvailable title={r.route.title} />;
  }
  return (
    <ScreenBoundary resetKey={path}>
      <Suspense fallback={<div className="page muted">Loading…</div>}>
        <Screen params={r.params} path={path} />
      </Suspense>
    </ScreenBoundary>
  );
}
