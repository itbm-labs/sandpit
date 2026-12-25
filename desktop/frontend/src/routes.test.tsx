import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { hasScreen, navRoutes, resolve, routes, RouteView, sandboxTabs, screenNames } from "./routes.tsx";

describe("routes", () => {
  it("has a route for every screen", () => {
    for (const name of screenNames) {
      expect(routes.some((r) => r.screen === name), name).toBe(true);
    }
  });

  it("resolves the paths of all screens", () => {
    expect(resolve("/sandboxes")?.route.screen).toBe("sandboxes");
    expect(resolve("/sandboxes/sb-1")).toMatchObject({ route: { screen: "sandbox" }, params: { id: "sb-1" } });
    for (const tab of sandboxTabs) {
      expect(resolve(`/sandboxes/sb-1/${tab}`)).toMatchObject({ route: { screen: "sandbox" }, params: { id: "sb-1", tab } });
    }
    expect(resolve("/policy")?.route.screen).toBe("policy");
    expect(resolve("/approvals")?.route.screen).toBe("approvals");
    expect(resolve("/secrets")?.route.screen).toBe("secrets");
    expect(resolve("/secrets/mcp")).toMatchObject({ route: { screen: "mcp" } });
    expect(resolve("/mcp")?.route.screen).toBe("mcp");
    expect(resolve("/templates")?.route.screen).toBe("templates");
    expect(resolve("/templates/kits")).toMatchObject({ route: { screen: "kits" } });
    expect(resolve("/kits")?.route.screen).toBe("kits");
    expect(resolve("/settings")?.route.screen).toBe("settings");
    expect(resolve("/settings/updates")).toMatchObject({ route: { screen: "settings" }, params: { section: "updates" } });
    expect(resolve("/approval")).toMatchObject({ route: { screen: "approval", bare: true } });
    expect(resolve("/nope")).toBeNull();
  });

  it("puts the main screens in the sidebar", () => {
    expect(navRoutes().map((r) => r.nav)).toEqual(["Sandboxes", "Tasks", "History", "Usage", "Network policy", "Approvals", "Secrets", "MCP servers", "Templates", "Kits", "Settings"]);
  });

  it("only uses route paths that the Go side accepts", () => {
    // services.CheckRoute: letters, digits, "/", "_" and "-".
    for (const r of routes) {
      expect(r.pattern.replace(/:/g, "")).toMatch(/^[A-Za-z0-9/_-]*$/);
    }
  });

  it("has the Sandboxes screen", () => {
    expect(hasScreen("sandboxes")).toBe(true);
  });

  it("shows a note for a screen that this build does not have", async () => {
    const missing = screenNames.find((n) => !hasScreen(n));
    if (!missing) {
      return;
    }
    const r = routes.find((x) => x.screen === missing)!;
    render(<RouteView path={r.pattern.replace(/:[a-z]+/g, "x")} />);
    expect(await screen.findByTestId("not-available")).toBeTruthy();
  });

  it("shows the not found page for an unknown path", () => {
    render(<RouteView path="/no/such/page/here" />);
    expect(screen.getByTestId("not-found")).toBeTruthy();
  });
});
