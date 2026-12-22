// <ScreenBoundary> catches an error of a screen, so that the rest of the
// app still works. It shows no error text, because the text can hold data
// from the daemon.

import { Component, type ReactNode } from "react";
import { logFailure } from "../lib/errors.ts";

interface Props {
  children: ReactNode;
  /** resetKey: a new value shows the screen again. */
  resetKey: string;
}

interface State {
  failed: boolean;
  key: string;
}

export class ScreenBoundary extends Component<Props, State> {
  state: State = { failed: false, key: "" };

  static getDerivedStateFromError(): Partial<State> {
    return { failed: true };
  }

  static getDerivedStateFromProps(props: Props, state: State): Partial<State> | null {
    if (props.resetKey !== state.key) {
      return { failed: false, key: props.resetKey };
    }
    return null;
  }

  componentDidCatch(error: unknown): void {
    logFailure("a screen failed", error);
  }

  render(): ReactNode {
    if (this.state.failed) {
      return (
        <section className="page" data-testid="screen-error">
          <div className="note error" role="alert">
            <div>
              <p>This screen stopped because of an error in the app.</p>
              <p className="hint">Select Try again, go to another screen, or select Reload to load the app again.</p>
            </div>
            <div className="toolbar">
              <button type="button" className="btn small" onClick={() => this.setState({ failed: false })}>
                Try again
              </button>
              <button type="button" className="btn small" onClick={() => window.location.reload()}>
                Reload
              </button>
            </div>
          </div>
        </section>
      );
    }
    return this.props.children;
  }
}
