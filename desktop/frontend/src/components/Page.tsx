// <Page> is the frame of a screen: a title, a line under it, buttons on
// the right, and the content. The page of one thing of a list, for example
// of a sandbox, also has a breadcrumb: the way back to the list.

import { type ReactNode, useEffect } from "react";
import { href } from "../lib/router.ts";

/** Crumb is a screen over the page, for example the list of the sandboxes. */
export interface Crumb {
  label: string;
  path: string;
}

export interface PageProps {
  title: string;
  /** crumbs are the screens over this page. The title is the last entry of the breadcrumb. */
  crumbs?: readonly Crumb[];
  /** mark shows next to the title, for example the state of a sandbox. */
  mark?: ReactNode;
  subtitle?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  testId?: string;
  /** fill gives the page the height of the window: a part of the content scrolls, not the page. */
  fill?: boolean;
}

export function Page({ title, crumbs, mark, subtitle, actions, children, testId, fill = false }: PageProps) {
  useEffect(() => {
    document.title = `${title} - Sandpit`;
  }, [title]);
  return (
    <section className={fill ? "page fill" : "page"} data-testid={testId}>
      <header className="page-head">
        <div className="page-title">
          {crumbs && crumbs.length > 0 ? (
            <nav aria-label="Breadcrumb" className="crumbs" data-testid="breadcrumb">
              <ol>
                {crumbs.map((c) => (
                  <li key={c.path}>
                    <a href={href(c.path)}>{c.label}</a>
                  </li>
                ))}
                <li aria-current="page">{title}</li>
              </ol>
            </nav>
          ) : null}
          <div className="title-line">
            <h1>{title}</h1>
            {mark}
          </div>
          {subtitle ? <p className="page-sub">{subtitle}</p> : null}
        </div>
        {actions ? <div className="toolbar">{actions}</div> : null}
      </header>
      {children}
    </section>
  );
}
