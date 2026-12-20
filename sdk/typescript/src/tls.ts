// This file reads and checks the client bundle of a tcp:// host (format
// sandpit-tls-client/1), with the rules of the Go SDK
// (pkg/client/transport_tls.go).

import { X509Certificate, createPrivateKey } from "node:crypto";
import { closeSync, fstatSync, openSync, readSync, statSync, type Stats } from "node:fs";
import { TLSBundleError } from "./errors.js";
import type { TLSClientBundle } from "./generated/types.js";
import { parseTCPHost } from "./host.js";
import { cleanText, goQuote } from "./text.js";

/** The format of a client bundle that this SDK reads. */
export const TLS_BUNDLE_FORMAT = "sandpit-tls-client/1";

/** The largest client bundle file that the SDK reads, in bytes. */
export const MAX_TLS_BUNDLE_SIZE = 64 * 1024;

/** The longest API token, in bytes. */
export const MAX_TOKEN_LENGTH = 512;

// tokenURIPrefix starts the URI SAN of a client certificate that is for
// one token: sandpit:token:<token ID>.
const tokenURIPrefix = "sandpit:token:";

/**
 * The TLS settings of a connection to a tcp:// host. All values are PEM
 * text. The connection always uses TLS 1.3 and checks the server
 * certificate.
 */
export interface TLSOptions {
  /**
   * The CA certificates of the server certificate. With no value, the
   * connection uses the CA certificates of Node.js.
   */
  ca?: string | string[];
  /** The client certificate, with its chain. */
  cert: string;
  /** The private key of the client certificate. */
  key: string;
  /**
   * The name in the server certificate. The default is the host name of
   * the tcp:// host.
   */
  servername?: string;
}

/**
 * checkToken checks the value of an API token: at most 512 bytes, and only
 * visible ASCII characters. The message of the error never has the value.
 */
export function checkToken(token: string): void {
  if (Buffer.byteLength(token) > MAX_TOKEN_LENGTH) {
    throw new Error("the API token is too long");
  }
  for (let i = 0; i < token.length; i++) {
    const c = token.charCodeAt(i);
    if (c <= 0x20 || c >= 0x7f) {
      throw new Error(
        "the API token has a character that is not allowed: a token has only visible ASCII characters, with no space or line break",
      );
    }
  }
}

/**
 * parseTLSBundle reads a client bundle from its JSON text, and checks it:
 * the format, the tcp:// host, the token, the CA certificate, the client
 * certificate and its key, and the token ID in the certificate. It does
 * not check the expiry: readTLSBundle does.
 */
export function parseTLSBundle(data: string | Uint8Array): TLSClientBundle {
  const size = typeof data === "string" ? Buffer.byteLength(data) : data.byteLength;
  if (size > MAX_TLS_BUNDLE_SIZE) {
    throw new TLSBundleError(`the bundle is larger than ${MAX_TLS_BUNDLE_SIZE} bytes`);
  }
  const text = typeof data === "string" ? data : Buffer.from(data.buffer, data.byteOffset, data.byteLength).toString("utf8");
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch {
    throw new TLSBundleError("the bundle is not a valid JSON object");
  }
  if (raw === null || typeof raw !== "object" || Array.isArray(raw)) {
    throw new TLSBundleError("the bundle is not a valid JSON object");
  }
  const o = raw as Record<string, unknown>;
  const format = str(o.format);
  if (format !== TLS_BUNDLE_FORMAT) {
    throw new TLSBundleError(`the bundle has the format ${goQuote(cleanText(format, 64))}; this client reads ${TLS_BUNDLE_FORMAT}`);
  }
  const host = str(o.host);
  try {
    if (!host.startsWith("tcp://")) {
      throw new Error("not tcp");
    }
    parseTCPHost(host);
  } catch {
    throw new TLSBundleError("the host of the bundle is not a valid tcp://host:port address");
  }
  const token = isObject(o.token) ? o.token : {};
  const value = str(token.value);
  if (value === "") {
    throw new TLSBundleError("the bundle has no token");
  }
  try {
    checkToken(value);
  } catch (err) {
    throw new TLSBundleError((err as Error).message);
  }
  const caPem = str(o.ca_pem);
  const certPem = str(o.cert_pem);
  const keyPem = str(o.key_pem);
  if (caCertificates(caPem).length === 0) {
    throw new TLSBundleError("the bundle has no valid CA certificate");
  }
  const leaf = clientLeaf(certPem, keyPem);
  const id = isObject(token.token) ? str(token.token.id) : "";
  for (const uri of certificateURIs(leaf)) {
    if (uri.startsWith(tokenURIPrefix) && uri.slice(tokenURIPrefix.length) !== id) {
      throw new TLSBundleError("the client certificate of the bundle is for another token");
    }
  }
  return raw as TLSClientBundle;
}

/**
 * readTLSBundle reads and checks a client bundle file. The file must be a
 * regular file of at most 64 KiB. On Linux and macOS, other users must
 * have no access to it (as ssh does for a private key): the bundle has a
 * private key and a token. A client certificate that has expired is
 * refused. The message of an error never has the key or the token.
 */
export function readTLSBundle(path: string, now: Date = new Date()): TLSClientBundle {
  let before: Stats;
  try {
    before = statSync(path);
  } catch (err) {
    throw new TLSBundleError(`read the TLS bundle: ${(err as Error).message}`);
  }
  if (!before.isFile()) {
    throw new TLSBundleError(`the TLS bundle ${path} is not a regular file`);
  }
  let fd: number;
  try {
    fd = openSync(path, "r");
  } catch (err) {
    throw new TLSBundleError(`read the TLS bundle: ${(err as Error).message}`);
  }
  let data: Buffer;
  try {
    const st = fstatSync(fd);
    if (!st.isFile() || st.dev !== before.dev || st.ino !== before.ino) {
      throw new TLSBundleError(`the TLS bundle ${path} changed while the client opened it`);
    }
    if (process.platform !== "win32" && (st.mode & 0o077) !== 0) {
      const mode = (st.mode & 0o777).toString(8).padStart(4, "0");
      throw new TLSBundleError(
        `the TLS bundle ${path}: other users can have access to the file (mode ${mode}); run chmod 600 on it`,
      );
    }
    data = readLimited(fd, MAX_TLS_BUNDLE_SIZE + 1);
  } finally {
    closeSync(fd);
  }
  let b: TLSClientBundle;
  try {
    b = parseTLSBundle(data);
  } catch (err) {
    throw new TLSBundleError(`the TLS bundle ${path}: ${(err as Error).message}`);
  }
  const leaf = clientLeaf(b.cert_pem, b.key_pem);
  const notAfter = new Date(leaf.validTo);
  if (!Number.isNaN(notAfter.getTime()) && now.getTime() > notAfter.getTime()) {
    throw new TLSBundleError(
      `the client certificate of the TLS bundle ${path} expired at ${notAfter.toISOString().replace(/\.\d{3}Z$/, "Z")}; make a new bundle on the server`,
    );
  }
  return b;
}

/**
 * tlsOptionsFromBundle returns the TLS settings of a client bundle that
 * parseTLSBundle or readTLSBundle checked.
 */
export function tlsOptionsFromBundle(b: TLSClientBundle): TLSOptions {
  return { ca: caCertificates(b.ca_pem), cert: b.cert_pem, key: b.key_pem };
}

/**
 * checkTLSOptions checks TLS settings that the caller gave: a client
 * certificate and a key that match, and CA certificates that are valid.
 */
export function checkTLSOptions(t: TLSOptions): void {
  if (!t.cert || !t.key) {
    throw new TLSBundleError("the TLS settings have no client certificate: the daemon asks for one");
  }
  clientLeaf(t.cert, t.key);
  if (t.ca !== undefined) {
    const list = Array.isArray(t.ca) ? t.ca : [t.ca];
    if (list.length === 0 || list.some((pem) => caCertificates(pem).length === 0)) {
      throw new TLSBundleError("the TLS settings have a CA certificate that is not valid");
    }
  }
}

// readLimited reads at most max bytes from the file descriptor fd.
function readLimited(fd: number, max: number): Buffer {
  const buf = Buffer.alloc(max);
  let n = 0;
  while (n < max) {
    const r = readSync(fd, buf, n, max - n, null);
    if (r === 0) {
      break;
    }
    n += r;
  }
  return buf.subarray(0, n);
}

// pemBlocks returns the PEM blocks of the type label in text.
function pemBlocks(text: string, label: string): string[] {
  const re = new RegExp(`-----BEGIN ${label}-----[\\s\\S]*?-----END ${label}-----`, "g");
  return text.match(re) ?? [];
}

// caCertificates returns the valid certificates in the PEM text, as Go's
// CertPool.AppendCertsFromPEM reads them.
function caCertificates(pem: string): string[] {
  const out: string[] = [];
  for (const block of pemBlocks(pem, "CERTIFICATE")) {
    try {
      out.push(new X509Certificate(block).toString());
    } catch {
      // Go skips a certificate that is not valid.
    }
  }
  return out;
}

// clientLeaf checks the client certificate and its key, as Go's
// tls.X509KeyPair does, and returns the first certificate.
function clientLeaf(certPem: string, keyPem: string): X509Certificate {
  const blocks = pemBlocks(certPem, "CERTIFICATE");
  if (blocks.length === 0) {
    throw new TLSBundleError("the client certificate or its key is not valid");
  }
  let leaf: X509Certificate;
  try {
    leaf = new X509Certificate(blocks[0]);
    if (!leaf.checkPrivateKey(createPrivateKey(keyPem))) {
      throw new Error("no match");
    }
  } catch {
    throw new TLSBundleError("the client certificate or its key is not valid");
  }
  return leaf;
}

/**
 * certificateURIs returns the URI names of the subject alternative names
 * of a certificate. Node.js gives a name that has a special character as
 * a JSON string. As in Go's url.URL.String, the scheme is in lower case.
 */
export function certificateURIs(cert: X509Certificate): string[] {
  const san = cert.subjectAltName ?? "";
  const out: string[] = [];
  let i = 0;
  while (i < san.length) {
    while (san[i] === " " || san[i] === ",") {
      i++;
    }
    const colon = san.indexOf(":", i);
    if (colon < 0) {
      break;
    }
    const kind = san.slice(i, colon);
    i = colon + 1;
    let value: string;
    if (san[i] === '"') {
      let j = i + 1;
      while (j < san.length && san[j] !== '"') {
        j += san[j] === "\\" ? 2 : 1;
      }
      try {
        value = JSON.parse(san.slice(i, j + 1)) as string;
      } catch {
        value = san.slice(i + 1, j);
      }
      i = j + 1;
    } else {
      const end = san.indexOf(", ", i);
      value = end < 0 ? san.slice(i) : san.slice(i, end);
      i = end < 0 ? san.length : end;
    }
    if (kind === "URI") {
      const c = value.indexOf(":");
      out.push(c > 0 ? value.slice(0, c).toLowerCase() + value.slice(c) : value);
    }
  }
  return out;
}

function isObject(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === "object" && !Array.isArray(v);
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}
