// <SecretsTabs> is the tab bar of the Secrets screen: the secrets and the
// MCP servers. Each tab has its own route.

import { href } from "../../lib/router.ts";

/** SecretsTab names a tab of the Secrets screen. */
export type SecretsTab = "secrets" | "mcp";

const tabs: { id: SecretsTab; label: string; path: string }[] = [
  { id: "secrets", label: "Secrets", path: "/secrets" },
  { id: "mcp", label: "MCP servers", path: "/secrets/mcp" },
];

export function SecretsTabs({ current }: { current: SecretsTab }) {
  return (
    <nav className="tabs secrets-tabs" aria-label="Views of the Secrets screen" data-testid="secrets-tabs">
      {tabs.map((t) => (
        <a key={t.id} className="tab" href={href(t.path)} aria-current={t.id === current ? "page" : undefined} data-testid={`tab-${t.id}`}>
          {t.label}
        </a>
      ))}
    </nav>
  );
}
