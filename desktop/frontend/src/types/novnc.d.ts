// Types of the part of noVNC (@novnc/novnc, core/rfb.js) that the Display
// tab uses. noVNC ships no types. See docs/API.md of noVNC.

declare module "@novnc/novnc" {
  /** RFBOptions are the options of a new RFB connection. */
  export interface RFBOptions {
    /** shared keeps the other viewers of the VNC server. The default is true. */
    shared?: boolean;
    credentials?: { username?: string; password?: string; target?: string };
    repeaterID?: string;
    wsProtocols?: string[];
  }

  /** RawChannel is a WebSocket, or an object that acts as one. */
  export interface RawChannel {
    binaryType: string;
    readonly protocol: string;
    readonly readyState: number | string;
    send(data: ArrayBuffer | ArrayBufferView | string): void;
    close(): void;
    onopen: ((ev: Event) => void) | null;
    onmessage: ((ev: { data: ArrayBuffer }) => void) | null;
    onclose: ((ev: { code: number; reason: string; wasClean: boolean }) => void) | null;
    onerror: ((ev: Event) => void) | null;
  }

  /** RFB is an RFB (VNC) client that draws the screen in a canvas in target. */
  export default class RFB extends EventTarget {
    constructor(target: HTMLElement, urlOrChannel: string | RawChannel, options?: RFBOptions);
    viewOnly: boolean;
    focusOnClick: boolean;
    clipViewport: boolean;
    dragViewport: boolean;
    scaleViewport: boolean;
    resizeSession: boolean;
    showDotCursor: boolean;
    background: string;
    qualityLevel: number;
    compressionLevel: number;
    readonly capabilities: { power: boolean };
    disconnect(): void;
    sendCtrlAltDel(): void;
    sendKey(keysym: number, code: string | null, down?: boolean): void;
    focus(options?: FocusOptions): void;
    blur(): void;
  }
}
