// The request to open the "New sandbox" dialog from any screen. The dialog is
// part of the Sandboxes screen, which can load after the request.

let waits = false;
let listener: (() => void) | null = null;

/** askNewSandbox asks the Sandboxes screen to open its dialog. */
export function askNewSandbox(): void {
  if (listener) {
    listener();
  } else {
    waits = true;
  }
}

/**
 * onNewSandbox calls cb for each request, and at once for a request that
 * waits. It returns a function that ends this.
 */
export function onNewSandbox(cb: () => void): () => void {
  listener = cb;
  if (waits) {
    waits = false;
    cb();
  }
  return () => {
    if (listener === cb) {
      listener = null;
    }
  };
}
