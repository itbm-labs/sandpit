// A fake of xterm.js for the unit tests: xterm.js needs a real browser. Use
// it with vi.mock. The Playwright tests use the real terminal.

type Listener<T> = (v: T) => void;

export class FakeTerminal {
  static all: FakeTerminal[] = [];
  options: Record<string, unknown>;
  cols = 80;
  rows = 24;
  output = "";
  pasted: string[] = [];
  selection = "";
  cleared = 0;
  focused = 0;
  addons: unknown[] = [];
  opened = false;
  disposed = false;
  keys: (e: KeyboardEvent) => boolean = () => true;
  private data: Listener<string>[] = [];
  private title: Listener<string>[] = [];
  constructor(options: Record<string, unknown>) {
    this.options = { ...options };
    FakeTerminal.all.push(this);
  }
  loadAddon(a: unknown) {
    this.addons.push(a);
  }
  open() {
    this.opened = true;
  }
  write(d: string | Uint8Array) {
    this.output += typeof d === "string" ? d : new TextDecoder().decode(d);
  }
  reset() {
    this.output = "";
  }
  clear() {
    this.cleared++;
  }
  focus() {
    this.focused++;
  }
  paste(text: string) {
    this.pasted.push(text);
    this.type(text);
  }
  selectAll() {
    this.selection = this.output;
  }
  hasSelection() {
    return this.selection !== "";
  }
  getSelection() {
    return this.selection;
  }
  attachCustomKeyEventHandler(fn: (e: KeyboardEvent) => boolean) {
    this.keys = fn;
  }
  dispose() {
    this.disposed = true;
  }
  onData(cb: Listener<string>) {
    this.data.push(cb);
    return { dispose: () => undefined };
  }
  onBinary() {
    return { dispose: () => undefined };
  }
  onResize() {
    return { dispose: () => undefined };
  }
  onTitleChange(cb: Listener<string>) {
    this.title.push(cb);
    return { dispose: () => undefined };
  }
  /** type sends text as if the user typed it. */
  type(d: string) {
    for (const cb of this.data) {
      cb(d);
    }
  }
  setTitle(t: string) {
    for (const cb of this.title) {
      cb(t);
    }
  }
}

export class FakeFitAddon {
  fit() {}
}

export class FakeSearchAddon {
  static calls: string[] = [];
  private results: Listener<{ resultIndex: number; resultCount: number }>[] = [];
  private go(how: string, text: string) {
    FakeSearchAddon.calls.push(`${how} ${text}`);
    this.results.forEach((cb) => cb({ resultIndex: 0, resultCount: 2 }));
    return true;
  }
  findNext(text: string) {
    return this.go("next", text);
  }
  findPrevious(text: string) {
    return this.go("previous", text);
  }
  clearDecorations() {}
  onDidChangeResults(cb: Listener<{ resultIndex: number; resultCount: number }>) {
    this.results.push(cb);
    return { dispose: () => undefined };
  }
}
