// <TemplateTabs> is the tab bar of the Templates screen: the templates and
// the kits. Each tab has its own route.

import { href } from "../../lib/router.ts";

/** TemplateTab names a tab of the Templates screen. */
export type TemplateTab = "templates" | "kits";

const tabs: { id: TemplateTab; label: string; path: string }[] = [
  { id: "templates", label: "Templates", path: "/templates" },
  { id: "kits", label: "Kits", path: "/templates/kits" },
];

export function TemplateTabs({ current }: { current: TemplateTab }) {
  return (
    <nav className="tabs tpl-tabs" aria-label="Views of the Templates screen" data-testid="templates-tabs">
      {tabs.map((t) => (
        <a key={t.id} className="tab" href={href(t.path)} aria-current={t.id === current ? "page" : undefined} data-testid={`tab-${t.id}`}>
          {t.label}
        </a>
      ))}
    </nav>
  );
}
