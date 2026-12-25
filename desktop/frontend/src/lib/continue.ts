// The sandboxes whose agent goes on with its last conversation when the
// user opens their terminal: a conversation of the history was copied to
// them (screens/history). Without this, the terminal starts the agent with a
// new conversation.

const waiting = new Set<string>();

/** continueNext makes the next agent session of a sandbox go on with the last conversation. */
export function continueNext(sandboxID: string): void {
  waiting.add(sandboxID);
}

/** continues tells if the next agent session of a sandbox goes on with the last conversation. */
export function continues(sandboxID: string): boolean {
  return waiting.has(sandboxID);
}

/** continueTaken forgets a sandbox: its terminal knows it now. */
export function continueTaken(sandboxID: string): void {
  waiting.delete(sandboxID);
}
