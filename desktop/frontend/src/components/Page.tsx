// <Page> is the frame of a screen: a title, a line under it, buttons on
// the right, and the content.

import { type ReactNode, useEffect } from "react";

export interface PageProps {
  title: string;
  subtitle?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  testId?: string;
}

export function Page({ title, subtitle, actions, children, testId }: PageProps) {
  useEffect(() => {
    document.title = `${title} - Sandpit`;
  }, [title]);
  return (
    <section className="page" data-testid={testId}>
      <header className="page-head">
        <div>
          <h1>{title}</h1>
          {subtitle ? <p className="page-sub">{subtitle}</p> : null}
        </div>
        {actions ? <div className="toolbar">{actions}</div> : null}
      </header>
      {children}
    </section>
  );
}
