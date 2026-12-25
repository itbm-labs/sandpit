// useFit asks the Go side to give the approval window the height of its
// content, so that the user sees the request and the buttons with no
// scrolling. The Go side limits the height; a longer request then scrolls
// above its buttons.
//
// The window gets a new height only for a new item, when it shows, and when
// the user opens the other details. Another item that waits does not change
// the height: the buttons must not move under the pointer of the user.

import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef } from "react";
import { logFailure } from "../../lib/errors.ts";
import { ApprovalService } from "../../lib/services.ts";

/** SettleTime is the time in milliseconds in which the hook corrects the height after a change of the window. */
const SettleTime = 1000;

/**
 * neededHeight returns the height that the page needs so that nothing in the
 * part that scrolls is hidden, and no space is empty.
 */
export function neededHeight(view: number, scroll: number, content: number): number {
  return Math.ceil(view - scroll + content);
}

/** useFit returns a function that fits the window again. body is the part that scrolls. */
export function useFit(body: RefObject<HTMLDivElement | null>, key: string): () => void {
  const until = useRef(0);
  // last is the last call. The same call again means that the window did
  // not change, for example at its largest height.
  const last = useRef("");
  const fit = useCallback(() => {
    const el = body.current;
    const content = el?.firstElementChild;
    if (!el || !(content instanceof HTMLElement) || content.offsetHeight === 0) {
      return;
    }
    const view = window.innerHeight;
    const need = neededHeight(view, el.clientHeight, content.offsetHeight);
    const call = `${need} ${view}`;
    if (need === view || last.current === call) {
      return;
    }
    last.current = call;
    ApprovalService.FitWindow(need, view).catch((err: unknown) => logFailure("the approval window did not change its height", err));
  }, [body]);

  const start = useCallback(() => {
    until.current = Date.now() + SettleTime;
    fit();
  }, [fit]);

  useLayoutEffect(start, [start, key]);

  // The first change can miss by some pixels, for example when the size of
  // the window has a title bar. A change by the user later stays.
  useEffect(() => {
    const onResize = () => {
      if (Date.now() < until.current) {
        fit();
      }
    };
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, [fit]);
  return start;
}
