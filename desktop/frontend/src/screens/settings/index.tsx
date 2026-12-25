// The Settings screen: the list of the parts, and one part beside it. Each
// part has the route #/settings/<part>, and #/settings shows the first part. Each part module
// registers itself (see sections.ts): this file only imports it. To add a
// part, add one import line below, for example: import "./Updates.tsx";

import "./DaemonSection.tsx";
import "./RemoteSection.tsx";
import "./DefaultsSection.tsx";
import "./PluginsSection.tsx";
import "./HistorySection.tsx";
import "./ApprovalsSection.tsx";
import "./AppSection.tsx";
import "./NotificationsSection.tsx";
import "./Updates.tsx";
import "./LogSection.tsx";
import "./SinksSection.tsx";
import "./DoctorSection.tsx";

import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { href } from "../../lib/router.ts";
import type { ScreenProps } from "../../routes.tsx";
import { allSections, findSection } from "./sections.ts";
import "./settings.css";

export default function SettingsScreen({ params }: ScreenProps) {
  const sections = allSections();
  const id = params.section ?? sections[0]?.id ?? "";
  const current = findSection(id);
  const Part = current?.component;
  return (
    <Page title="Settings" testId="screen-settings">
      <div className="settings-layout">
        <nav className="settings-list" aria-label="Settings sections">
          {sections.map((s) => (
            <a
              key={s.id}
              href={href(`/settings/${s.id}`)}
              className="settings-link"
              aria-current={s.id === id ? "page" : undefined}
              data-testid={`settings-tab-${s.id}`}
            >
              {s.title}
            </a>
          ))}
        </nav>
        {Part ? (
          <Part key={id} />
        ) : (
          <div className="note warn" data-testid="settings-unknown">
            <p>
              The settings have no part “<Untrusted value={id} max={32} />”. Select a part in the list.
            </p>
          </div>
        )}
      </div>
    </Page>
  );
}
