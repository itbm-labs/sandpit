// <NotAvailable> is the screen of a route whose screen is not in this
// build of the front end.

import { href } from "../lib/router.ts";
import { Page } from "./Page.tsx";

export function NotAvailable({ title }: { title: string }) {
  return (
    <Page title={title} testId="not-available">
      <div className="note info placeholder">
        <div>
          <p>This screen is not available in this version of the app.</p>
          <p className="hint">
            Use the CLI for this task, or go back to <a href={href("/sandboxes")}>Sandboxes</a>.
          </p>
        </div>
      </div>
    </Page>
  );
}

export function NotFound() {
  return (
    <Page title="Page not found" testId="not-found">
      <div className="note info placeholder">
        <p>
          The app has no page at this address. Go to <a href={href("/sandboxes")}>Sandboxes</a>.
        </p>
      </div>
    </Page>
  );
}
