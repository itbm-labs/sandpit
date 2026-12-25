// Sandpit made this file. It tells Sandpit what OpenCode does now: it
// works, it waits for you, or it finished. Sandpit writes the file again
// at each start of the sandbox. To turn it off, set agent_hooks to false in
// the settings of Sandpit.
//
// This is a plug-in of the terminal interface. A plug-in of the server gets
// the same events, but OpenCode then installs npm packages before it starts
// the first time, which can take minutes.
import { spawn } from "node:child_process"
import { existsSync } from "node:fs"

const command = "/run/sandpit-browser/state/sandpit-agent-state"
const maxText = 2000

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
}

const tui = async (api) => {
  if (!existsSync(command)) return

  const children = new Set() // the sessions of subagents
  const busy = new Set()
  const failed = new Map() // the error of a session that still works
  const answer = new Map() // the last text of the agent
  const users = new Set() // the messages of the user

  const on = (type, handler) => api.event.on(type, (event) => handler(event?.properties ?? {}))

  const isChild = (p) => {
    if (p.info?.parentID) children.add(p.info.id)
  }
  const isIdle = (id) => {
    if (children.has(id) || !busy.delete(id)) return
    const error = failed.get(id)
    failed.delete(id)
    if (error?.name === "MessageAbortedError") return tell("Interrupt")
    if (error) return tell("StopFailure", { error: { message: error.data?.message ?? error.name } })
    tell("Stop", { last_assistant_message: answer.get(id) ?? "" })
  }

  on("session.created", isChild)
  on("session.updated", isChild)
  on("message.updated", (p) => {
    if (p.info?.role !== "user") return
    if (users.size > 1000) users.clear()
    users.add(p.info.id)
  })
  on("message.part.updated", (p) => {
    if (p.part?.type === "text" && p.part.text && !users.has(p.part.messageID)) {
      answer.set(p.part.sessionID, p.part.text.slice(0, maxText))
    }
  })
  on("session.error", (p) => {
    if (p.sessionID && p.error) failed.set(p.sessionID, p.error)
  })
  on("session.status", (p) => {
    const id = p.sessionID
    if (p.status?.type === "idle") return isIdle(id)
    if (children.has(id) || busy.has(id)) return
    busy.add(id)
    failed.delete(id)
    answer.delete(id)
    tell("UserPromptSubmit")
  })
  on("session.idle", (p) => isIdle(p.sessionID))

  // A subagent can ask too.
  on("permission.asked", (p) => tell("PermissionRequest", { tool_name: p.permission ?? "" }))
  on("question.asked", (p) => tell("Elicitation", { message: p.questions?.[0]?.question ?? "" }))
  for (const type of ["permission.replied", "question.replied", "question.rejected"]) {
    on(type, () => tell("ElicitationResult"))
  }

  tell("SessionStart")
}

export default { id: "sandpit-agent-state", tui }
