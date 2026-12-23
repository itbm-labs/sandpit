// This file has the paths and the options of the file copy streams of a
// sandbox (GET and PUT /v1/sandboxes/{id}/files). The streams are raw tar
// streams: the SDK does not read or write tar entries. The rules follow
// the Go SDK (pkg/client/files.go).

import { withQuery } from "./http.js";

/** The options of copyFrom. */
export interface CopyFromOptions {
  /** Copy the target of a symbolic link, not the link. The default is false. */
  followLinks?: boolean;
  /** A signal that stops the request and the stream. */
  signal?: AbortSignal;
}

/**
 * filesPath returns the path of the files API for a sandbox and an
 * absolute path in the sandbox, with the query.
 */
export function filesPath(sandbox: string, path: string, followLinks = false): string {
  if (typeof path !== "string" || path === "") {
    throw new TypeError("the path in the sandbox must not be empty");
  }
  if (path.includes("\0")) {
    throw new TypeError("the path in the sandbox must not have a NUL character");
  }
  const q = new URLSearchParams({ path });
  if (followLinks) {
    q.set("follow_links", "true");
  }
  return withQuery(`/v1/sandboxes/${encodeURIComponent(sandbox)}/files`, q);
}
