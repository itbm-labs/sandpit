// Test helpers of the screens: they look for a text in the state of the
// React components and in the page. A secret value must be in neither
// after the app sent it.

/** isNode tells if a value is a DOM node, which the scan skips. */
function isNode(v: unknown): boolean {
  return typeof Node !== "undefined" && v instanceof Node;
}

interface FiberLike {
  child: FiberLike | null;
  sibling: FiberLike | null;
  memoizedState: unknown;
  memoizedProps: unknown;
  pendingProps: unknown;
}

function isFiber(v: unknown): v is FiberLike {
  return typeof v === "object" && v !== null && "memoizedState" in v && "child" in v && "sibling" in v && "return" in v;
}

/** valueHas looks for text in a value, at most depth levels deep. */
function valueHas(v: unknown, text: string, seen: Set<unknown>, depth: number): boolean {
  if (typeof v === "string") {
    return v.includes(text);
  }
  if (typeof v !== "object" || v === null || depth <= 0 || seen.has(v) || isNode(v) || isFiber(v)) {
    return false;
  }
  seen.add(v);
  if (Array.isArray(v)) {
    return v.some((x) => valueHas(x, text, seen, depth - 1));
  }
  for (const k of Object.keys(v)) {
    // The owner and the return links lead back into the tree, which the
    // walk of fibers covers.
    if (k === "_owner" || k === "return" || k === "stateNode") {
      continue;
    }
    if (valueHas((v as Record<string, unknown>)[k], text, seen, depth - 1)) {
      return true;
    }
  }
  return false;
}

/**
 * reactStateHas tells if the state or the props of a component in the
 * React tree of a container hold text. It walks all fibers from the root
 * of the container, and reads the hooks (state, refs, memos and effects)
 * and the props of each one.
 */
export function reactStateHas(container: Element, text: string): boolean {
  const key = Object.keys(container).find((k) => k.startsWith("__reactContainer$"));
  if (!key) {
    throw new Error("the container has no React root");
  }
  const root = (container as unknown as Record<string, unknown>)[key];
  if (!isFiber(root)) {
    throw new Error("the React root is not a fiber");
  }
  const seen = new Set<unknown>();
  const stack: FiberLike[] = [root];
  let fibers = 0;
  while (stack.length > 0) {
    const f = stack.pop()!;
    fibers++;
    if (valueHas(f.memoizedState, text, seen, 12) || valueHas(f.memoizedProps, text, seen, 8) || valueHas(f.pendingProps, text, seen, 8)) {
      return true;
    }
    if (f.sibling) {
      stack.push(f.sibling);
    }
    if (f.child) {
      stack.push(f.child);
    }
  }
  if (fibers < 3) {
    throw new Error("the React tree is empty");
  }
  return false;
}

/**
 * pageHas tells if the page shows text: in its text, in an attribute or in
 * the value of a form field.
 */
export function pageHas(text: string): boolean {
  if ((document.body.textContent ?? "").includes(text)) {
    return true;
  }
  for (const el of document.body.querySelectorAll("*")) {
    for (const a of Array.from(el.attributes)) {
      if (a.value.includes(text)) {
        return true;
      }
    }
    if ((el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) && el.value.includes(text)) {
      return true;
    }
  }
  return false;
}
