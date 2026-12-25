// The host patterns of the network policy, with the rules of the daemon
// (internal/policy/pattern_impl.go and private.go). The app uses them only to
// tell what a rule does with a row of the log. The daemon has the last word.
// The tests of both sides read internal/policy/testdata/patterns.json.

/** Addr is an IP address. An IPv4 address in an IPv6 address is an IPv4 address. */
interface Addr {
  bits: 32 | 128;
  value: bigint;
}

interface Net extends Addr {
  prefix: number;
}

/** HostPattern is a parsed pattern. */
export interface HostPattern {
  /** port is 0 for all ports. */
  port: number;
  /** name is the name after the wildcard, in lower case. */
  name: string;
  /** wildcard is "" for the exact name, "*" for one more part, "**." for one or more, and "**" for all hosts. */
  wildcard: "" | "*" | "**." | "**";
  /** net is set for an address or a range. */
  net: Net | null;
}

const hostServices = "host.sandpit.internal";
const gateway = "gateway.sandpit.internal";

function parseV4(s: string): bigint | null {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(s);
  if (!m || m.slice(1).some((p) => Number(p) > 255 || (p.length > 1 && p[0] === "0"))) {
    return null;
  }
  return m.slice(1).reduce((n, p) => (n << 8n) | BigInt(p), 0n);
}

/** parseAddr reads an IP address. A zone does not count. */
export function parseAddr(s: string): Addr | null {
  const v4 = parseV4(s);
  if (v4 !== null) {
    return { bits: 32, value: v4 };
  }
  let text = s.replace(/%.*$/, "");
  if (!text.includes(":")) {
    return null;
  }
  // The last part can be an IPv4 address.
  const last = text.slice(text.lastIndexOf(":") + 1);
  if (last.includes(".")) {
    const n = parseV4(last);
    if (n === null) {
      return null;
    }
    text = `${text.slice(0, -last.length)}${(n >> 16n).toString(16)}:${(n & 0xffffn).toString(16)}`;
  }
  const halves = text.split("::");
  const groups = halves.map((h) => (h === "" ? [] : h.split(":")));
  const count = groups.reduce((n, g) => n + g.length, 0);
  if (halves.length > 2 || (halves.length === 2 ? count > 7 : count !== 8) || groups.flat().some((g) => !/^[0-9a-f]{1,4}$/i.test(g))) {
    return null;
  }
  const all = halves.length === 2 ? [...groups[0], ...Array<string>(8 - count).fill("0"), ...groups[1]] : groups[0];
  const value = all.reduce((n, g) => (n << 16n) | BigInt(`0x${g}`), 0n);
  return value >> 32n === 0xffffn ? { bits: 32, value: value & 0xffffffffn } : { bits: 128, value };
}

function parseNet(s: string): Net | null {
  const slash = s.indexOf("/");
  const addr = parseAddr(slash < 0 ? s : s.slice(0, slash));
  if (!addr) {
    return null;
  }
  const prefix = slash < 0 ? addr.bits : /^\d{1,3}$/.test(s.slice(slash + 1)) ? Number(s.slice(slash + 1)) : -1;
  return prefix < 0 || prefix > addr.bits ? null : { ...addr, prefix };
}

function contains(net: Net, a: Addr): boolean {
  const rest = BigInt(net.bits - net.prefix);
  return a.bits === net.bits && a.value >> rest === net.value >> rest;
}

const nets = (list: string): Net[] => list.split(" ").map((s) => parseNet(s) as Net);

const privateNets = nets(
  "0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 168.63.129.16 169.254.0.0/16 172.16.0.0/12 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 192.168.0.0/16 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 224.0.0.0/4 240.0.0.0/4 " +
    "::/96 100::/64 64:ff9b:1::/48 2001:2::/48 2001:db8::/32 3fff::/20 fc00::/7 fe80::/10 fec0::/10 ff00::/8",
);

// These ranges hold an IPv4 address, after a number of bits from the right.
const holdsV4 = [
  { net: parseNet("64:ff9b::/96") as Net, shift: 0n },
  { net: parseNet("::ffff:0:0:0/96") as Net, shift: 0n },
  { net: parseNet("2002::/16") as Net, shift: 80n },
];

/** isPrivate tells if an address is not on the internet. The pattern "**" does not match it. */
function isPrivate(a: Addr): boolean {
  const v4 = holdsV4.find((h) => contains(h.net, a));
  return privateNets.some((n) => contains(n, a)) || (!!v4 && isPrivate({ bits: 32, value: (a.value >> v4.shift) & 0xffffffffn }));
}

/** cleanName returns a host name in the form that the daemon compares, or "". */
function cleanName(s: string): string {
  let name = s.toLowerCase().replace(/\.$/, "");
  if (/[^\u0021-\u007e]/.test(name)) {
    // An international name: the page knows its ASCII form.
    try {
      name = new URL(`https://${name}`).hostname;
    } catch {
      return "";
    }
  }
  return /^[a-z0-9_-]+(\.[a-z0-9_-]+)*$/.test(name) ? name : "";
}

function parsePort(s: string): number {
  const n = /^\d{1,5}$/.test(s) ? Number(s) : 0;
  return n <= 65535 ? n : 0;
}

/** parseHostPattern reads a pattern of a rule, for example "**.example.com:443". It returns null for a text that is not a pattern. */
export function parseHostPattern(text: string): HostPattern | null {
  const s = text.trim().toLowerCase();
  let host = s;
  let port = 0;
  const m = /^\[([^\]]*)\](?::(.*))?$/.exec(s) ?? (/^[^:]*:[^:]*$/.test(s) ? /^([^:]*):(.*)$/.exec(s) : null);
  if (m) {
    host = m[1];
    if (m[2] !== undefined) {
      port = parsePort(m[2]);
      if (port === 0) {
        return null;
      }
    }
  }
  const net = parseNet(host);
  if (net) {
    return { port, name: "", wildcard: "", net };
  }
  if (host === "**") {
    return { port, name: "", wildcard: "**", net: null };
  }
  const wildcard = host.startsWith("**.") ? "**." : host.startsWith("*.") ? "*" : "";
  const name = cleanName(host.slice(wildcard === "**." ? 3 : wildcard === "*" ? 2 : 0));
  return name === "" ? null : { port, name, wildcard, net: null };
}

/** Target is a host of the log: its name, its address, or both. */
export interface Target {
  host?: string;
  ip?: string;
  port: number;
}

/** matchesHost tells if a pattern matches a host. As in the daemon, the name or the address is enough. */
export function matchesHost(p: HostPattern, t: Target): boolean {
  if (p.port !== 0 && p.port !== t.port) {
    return false;
  }
  const literal = parseAddr((t.host ?? "").replace(/^\[(.*)\]$/, "$1"));
  const name = literal ? "" : cleanName(t.host ?? "");
  return (name !== "" && matchesName(p, name)) || [literal, parseAddr(t.ip ?? "")].some((a) => !!a && matchesAddr(p, a));
}

function matchesName(p: HostPattern, name: string): boolean {
  if (p.net) {
    return false;
  }
  switch (p.wildcard) {
    case "**":
      return name !== hostServices && name !== gateway;
    case "":
      return name === p.name;
    default:
      if (name === hostServices || !name.endsWith(`.${p.name}`)) {
        return false;
      }
      return p.wildcard === "**." || !name.slice(0, -p.name.length - 1).includes(".");
  }
}

function matchesAddr(p: HostPattern, a: Addr): boolean {
  return p.net ? contains(p.net, a) : p.wildcard === "**" && !isPrivate(a);
}
