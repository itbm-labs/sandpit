// Sandpit made this file. It tells Sandpit what OpenCode does now: it
// works, it waits for you, or it finished. Sandpit writes the file again
// at each start of the sandbox. To turn it off, set agent_hooks to false in
// the settings of Sandpit.
import { spawn } from "node:child_process"
import { existsSync } from "node:fs"

const command = "/run/sandpit-browser/state/sandpit-agent-state"
const maxText = 2000

export const SandpitAgentState = async () => {
  if (!existsSync(command)) return {}

  // The reports go one after the other, so that they arrive in sequence.
  let last = Promise.resolve()
  const tell = (event, payload = {}) => {
    last = last.then(
      () =>
        new Promise((done) => {
          try {
            const child = spawn(command, ["hook", event], { stdio: ["pipe", "ignore", "ignore"] })
            child.on("error", done)
            child.on("close", done)
            child.stdin.on("error", () => {})
            child.stdin.end(JSON.stringify(payload))
          } catch {
            done()
          }
        }),
    )
    return last
  }

  const children = new Set() // the sessions of subagents
  const busy = new Set()
  const failed = new Map() // the error of a session that still works
  const answer = new Map() // the last text of the agent
  const users = new Set() // the messages of the user

  const isIdle = async (id) => {
    if (!busy.delete(id)) return
    const error = failed.get(id)
    failed.delete(id)
    if (error?.name === "MessageAbortedError") return tell("Interrupt")
    if (error) return tell("StopFailure", { error: { message: error.data?.message ?? error.name } })
    return tell("Stop", { last_assistant_message: answer.get(id) ?? "" })
  }

  tell("SessionStart")

  return {
    event: async ({ event }) => {
      const p = event?.properties ?? {}
      const id = p.sessionID
      switch (event?.type) {
        case "session.created":
        case "session.updated":
          if (p.info?.parentID) children.add(p.info.id)
          return
        case "message.updated":
          if (p.info?.role === "user") {
            if (users.size > 1000) users.clear()
            users.add(p.info.id)
          }
          return
        case "message.part.updated":
          if (p.part?.type === "text" && p.part.text && !users.has(p.part.messageID)) {
            answer.set(p.part.sessionID, p.part.text.slice(0, maxText))
          }
          return
        case "session.error":
          if (id && p.error) failed.set(id, p.error)
          return
        case "session.status":
          if (children.has(id)) return
          if (p.status?.type === "idle") return isIdle(id)
          if (busy.has(id)) return
          busy.add(id)
          failed.delete(id)
          answer.delete(id)
          return tell("UserPromptSubmit")
        case "session.idle":
          if (children.has(id)) return
          return isIdle(id)
        // A subagent can ask too.
        case "permission.asked":
        case "permission.updated":
          return tell("PermissionRequest", { tool_name: p.permission ?? p.type ?? "" })
        case "question.asked":
          return tell("Elicitation", { message: p.questions?.[0]?.question ?? "" })
        case "permission.replied":
        case "question.replied":
        case "question.rejected":
          return tell("ElicitationResult")
      }
    },
  }
}
