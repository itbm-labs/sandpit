// What the dialogs for a new sandbox know about the computer and about the
// workspace folder that the user typed.

import { useEffect, useState } from "react";
import { attempt, useCall } from "../../lib/call.ts";
import { AppService, type Folder } from "../../lib/services.ts";
import { type Facts, pathProblem } from "./create.ts";

/** ComputerFacts are the facts for the checks, and the value of --host. */
export interface ComputerFacts extends Facts {
  host: string;
}

function onWindows(): boolean {
  return typeof navigator !== "undefined" && /^win/i.test(navigator.platform);
}

/** useComputer returns what the app knows about the computer. */
export function useComputer(): ComputerFacts {
  const { data } = useCall(() => AppService.Computer(), []);
  return { windows: onWindows(), cpus: data?.cpus ?? 0, host: data?.host ?? "" };
}

/** checkDelay is the time in ms between the last key and the look at the folder. */
const checkDelay = 250;

/** useFolder looks at the folder that the user typed. It returns null until the app knows it. */
export function useFolder(path: string, facts: Facts): Folder | null {
  const typed = path.trim();
  const ok = typed !== "" && pathProblem(typed, "the folder", facts) === "";
  const [found, setFound] = useState<{ typed: string; folder: Folder | null }>({ typed: "", folder: null });
  useEffect(() => {
    if (!ok) {
      return;
    }
    let live = true;
    let cancel: (() => void) | undefined;
    const timer = setTimeout(() => {
      const p = AppService.CheckFolder(typed);
      cancel = () => p.cancel();
      void attempt(p).then((r) => {
        if (live) {
          setFound({ typed, folder: r.value ?? null });
        }
      });
    }, checkDelay);
    return () => {
      live = false;
      clearTimeout(timer);
      cancel?.();
    };
  }, [typed, ok]);
  return ok && found.typed === typed ? found.folder : null;
}

/** FolderNote is a note on the workspace folder. The daemon has the last word, so it does not stop the user. */
export interface FolderNote {
  text: string;
  /** useRepo tells that the top folder of the repository is the better folder. */
  useRepo?: boolean;
}

/** folderNote returns what the user must know about a folder before the create, or null. The mode "task" is for a new task, which can run in each folder of a repository. */
export function folderNote(f: Folder | null, mode: string, worktree: boolean): FolderNote | null {
  switch (f?.state as string | undefined) {
    case "missing":
      return { text: "This folder does not exist. Make it first, or select another folder." };
    case "file":
      return { text: "This path is a file. Select a folder." };
    case "unreadable":
      return { text: "The app cannot read this folder. Examine its permissions, or select another folder." };
    case "ok":
      break;
    default:
      return null;
  }
  const repo = f?.repo ?? "";
  if (mode === "task") {
    return repo === "" ? { text: "A task needs a Git repository, and this folder is in none." } : null;
  }
  if (mode === "clone" || worktree) {
    const what = mode === "clone" ? "The mode Clone" : "A new worktree";
    if (repo === "") {
      return { text: `${what} needs a Git repository, and this folder is in none.` };
    }
    if (mode === "clone" && repo !== f?.path) {
      return { text: `${what} needs the top folder of the Git repository.`, useRepo: true };
    }
  }
  if (f?.home && mode === "direct") {
    return { text: "This is your home folder. The agent can read and change each file in it, also your keys and settings. Select the folder of one project." };
  }
  if (repo !== "" && repo !== f?.path && !worktree) {
    return { text: "This folder is a part of a Git repository. Git does not work in the sandbox, because the sandbox does not get the top folder.", useRepo: true };
  }
  return null;
}
