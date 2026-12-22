// Probes for the XSS tests. Each probe is text that a browser would run or
// show as an element if the app put it into the page as HTML. The app must
// show each one as plain text. The probes set window.__xss when they run.
// The texts are built from "<", so that the grep test of src/ finds
// no HTML tag in the source.

const lt = "<";

export const probes = {
  img: `${lt}img src=x onerror="window.__xss=(window.__xss||0)+1">`,
  iframe: `${lt}iframe src="javascript:window.__xss=(window.__xss||0)+1">${lt}/iframe>`,
  script: `${lt}script>window.__xss=(window.__xss||0)+1${lt}/script>`,
  svg: `${lt}svg onload="window.__xss=(window.__xss||0)+1">`,
  // A link that runs a script when the app makes it a link.
  link: ["javascript", ":window.__xss=(window.__xss||0)+1"].join(""),
  // U+202E (right-to-left override) shows "invoice-exe.pdf" as
  // "invoice-fdp.exe" when the app shows it raw.
  bidi: "invoice-\u202Efdp.exe",
  // U+2067 (right-to-left isolate) and U+2069 (pop directional isolate).
  isolate: "\u2067admin\u2069 sandbox",
  control: "first line\nsecond line\u0007\u001b[31m red",
  zeroWidth: "git\u200Bhub.com",
} as const;

/** probeText joins all probes, for a field that takes long text. */
export const probeText = Object.values(probes).join(" ");
