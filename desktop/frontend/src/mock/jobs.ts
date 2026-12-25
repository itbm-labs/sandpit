// The mock of JobService: jobs that go through the phases download, build
// and create, as desktop/internal/services/job.go does. Each phase takes
// the opDelay of the mock state.

import type { api, Job } from "../lib/services.ts";
import { baseImage, type MockState, officialNames, officialRef } from "./data.ts";
import { emit, MockError } from "./runtime.ts";

/** baseBytes is the size of the base image. */
const baseBytes = 1_533_542_400;

/** ticks is the number of progress events of a phase. */
const ticks = 4;

const buildSteps = [
  "#5 [1/4] FROM ghcr.io/itbm-labs/sandpit/base:1",
  "#6 [2/4] RUN curl -fsSL https://downloads.example/agent.tar.gz -o /tmp/agent.tar.gz",
  "#7 [3/4] RUN tar -xzf /tmp/agent.tar.gz -C /opt/agent",
  "#8 [4/4] COPY entrypoint.sh /usr/local/bin/",
];

/** JobHost is the part of the mock that the jobs need. */
export interface JobHost {
  state: () => MockState;
  later: (ms: number, fn: () => void) => void;
  nextID: (prefix: string) => string;
  now: () => string;
  needDaemon: () => void;
  /** expandHome returns the absolute path of a host path that can start with "~". */
  expandHome: (path: string) => string;
  /** newSandbox checks a create request and returns the sandbox, which the list does not have yet. */
  newSandbox: (req: api.SandboxCreate) => api.Sandbox;
  /** addNetworkRule adds the rule for the network access of a new sandbox. */
  addNetworkRule: (sb: api.Sandbox, network: string) => void;
  setSandboxState: (sb: api.Sandbox, st: string) => void;
  /** startSandbox sets the values of a sandbox that runs. */
  startSandbox: (sb: api.Sandbox) => void;
}

/** hasTemplate tells if the mock host has a template. */
export function hasTemplate(state: MockState, ref: string): boolean {
  return state.templates.some((t) => t.ref === ref);
}

let rev = 0;

/** jobService returns the methods of JobService. */
export function jobService(h: JobHost): Record<string, (...args: never[]) => unknown> {
  const send = (job: Job) => {
    job.rev = ++rev;
    emit("sandpit:job", { ...job });
  };
  const running = (job: Job) => job.state === "running";
  const end = (job: Job, state: string, error?: Job["error"]) => {
    job.state = state as Job["state"];
    job.finished_at = h.now();
    job.cancelling = false;
    job.done_bytes = 0;
    job.total_bytes = 0;
    if (error) {
      job.error = error;
    }
    send(job);
  };
  const add = (job: Partial<Job> & Pick<Job, "kind" | "phases">): Job => {
    const j: Job = {
      id: h.nextID("job"),
      rev: 0,
      state: "running" as Job["state"],
      phase: (job.phases?.[0] ?? "create") as Job["phase"],
      done_bytes: 0,
      total_bytes: 0,
      step: 0,
      steps: 0,
      started: false,
      reused: false,
      cancelling: false,
      started_at: h.now(),
      ...job,
    };
    h.state().jobs.push(j);
    send(j);
    return j;
  };
  const find = (id: string): Job => {
    const j = h.state().jobs.find((x) => x.id === id);
    if (!j) {
      throw new MockError("not_found", `job "${id}" not found`);
    }
    return j;
  };
  const addTemplate = (ref: string, agent: string | undefined, bytes: number) => {
    const st = h.state();
    if (!hasTemplate(st, ref)) {
      st.templates.push({ id: h.nextID("tpl"), ref, digest: "sha256:" + "4".repeat(12), agent, in_use: false, pulled_at: h.now(), size_bytes: bytes });
    }
  };

  // run does the phases of a job one after another.
  const run = (job: Job, done: () => void) => {
    const phases = [...(job.phases ?? [])];
    const phase = (n: number) => {
      job.phase = phases[n];
      job.step = 0;
      job.steps = 0;
      job.done_bytes = 0;
      job.total_bytes = 0;
      job.detail = "";
      let lines: string[] = [];
      if (job.phase === "build") {
        const id = h.nextID("build");
        lines = [];
        h.state().builds.push({ info: { id, request: { context: "", dockerfile: "", tag: "", build_args: null, official: job.official ?? "" }, started_at: h.now(), done: false, exit_code: 0, cancelled: false }, lines });
        job.build = id;
      }
      send(job);
      const tick = (i: number) => {
        if (!running(job)) {
          return;
        }
        if (job.cancelling) {
          stopBuild(job, "the build was cancelled");
          end(job, "cancelled");
          return;
        }
        const st = h.state();
        if (st.jobHold === job.phase && i === ticks / 2 + 1) {
          h.later(20, () => tick(i));
          return;
        }
        const fail = st.jobError;
        if (fail && i === ticks / 2 && (fail.phase === job.phase || n === phases.length - 1)) {
          st.jobError = null;
          stopBuild(job, fail.message);
          end(job, "failed", { code: fail.code, message: fail.message, hint: fail.hint });
          return;
        }
        if (i > ticks) {
          endPhase(job);
          if (n + 1 < phases.length) {
            phase(n + 1);
          } else {
            done();
          }
          return;
        }
        if (job.phase === "download") {
          job.total_bytes = baseBytes;
          job.done_bytes = Math.round((baseBytes * i) / ticks);
          job.detail = `downloading ${job.kind === "pull" ? job.template : baseImage}`;
        } else if (job.phase === "build") {
          job.step = i;
          job.steps = ticks;
          job.detail = buildSteps[i - 1];
          lines.push(buildSteps[i - 1]);
          emit("sandpit:build", { id: job.build, lines: [buildSteps[i - 1]], first: lines.length - 1, done: false, exit_code: 0 });
        } else {
          job.detail = i < ticks ? "preparing the file system" : "starting the sandbox";
        }
        send(job);
        h.later(h.state().opDelay / ticks, () => tick(i + 1));
      };
      h.later(h.state().opDelay / ticks, () => tick(1));
    };
    phase(0);
  };
  const stopBuild = (job: Job, error: string) => {
    const b = h.state().builds.find((x) => x.info.id === job.build);
    if (b && !b.info.done) {
      Object.assign(b.info, { done: true, cancelled: job.cancelling, exit_code: 1, error });
      emit("sandpit:build", { id: b.info.id, first: b.lines.length, done: true, exit_code: 1, error });
    }
  };
  const endPhase = (job: Job) => {
    if (job.phase === "download") {
      const ref = job.kind === "pull" ? (job.template ?? "") : baseImage;
      addTemplate(ref, ref === baseImage ? "shell" : undefined, baseBytes);
    } else if (job.phase === "build") {
      const b = h.state().builds.find((x) => x.info.id === job.build);
      if (b) {
        b.info.done = true;
        emit("sandpit:build", { id: b.info.id, first: b.lines.length, done: true, exit_code: 0 });
      }
      addTemplate(job.template ?? "", job.agent, baseBytes + 210_000_000);
    }
  };

  const createSandbox = (raw: api.SandboxCreate, network: string): Job => {
    h.needDaemon();
    const st = h.state();
    if (!["", "allow-all", "deny-all"].includes(network)) {
      throw new MockError("invalid_argument", "the network access is not valid");
    }
    const req = { ...raw };
    if (req.workspace) {
      req.workspace = h.expandHome(req.workspace);
    }
    if (req.mounts) {
      req.mounts = req.mounts.map((m) => {
        const source = h.expandHome(m.source);
        return { ...m, source, destination: m.destination || source };
      });
    }
    const same = st.jobs.find((x) => running(x) && !x.cancelling && JSON.stringify(st.jobRequests[x.id]) === JSON.stringify({ req, network }));
    if (same) {
      return same;
    }
    const mode = req.mode || "direct";
    const old = st.sandboxes.find((s) => !req.name && mode !== "mountless" && s.agent === req.agent && s.workspace === req.workspace && s.mode === mode && !!s.workspace);
    const sb = old ?? h.newSandbox(req);
    const official = req.template ? undefined : officialNames[req.agent];
    const template = sb.template.ref;
    const phases: string[] = [];
    if (!old && !hasTemplate(st, template)) {
      if (official && !hasTemplate(st, baseImage)) {
        phases.push("download");
      }
      phases.push(official ? "build" : "download");
    }
    phases.push("create");
    const job = add({
      kind: "sandbox" as Job["kind"],
      phases: phases as Job["phases"],
      agent: req.agent,
      folder: req.workspace ?? "",
      mode: req.mode ?? "",
      name: req.name || (old ? old.name : ""),
      template,
      official,
      started: req.start !== false,
      reused: !!old,
      sandbox: old?.id,
    });
    st.jobRequests[job.id] = { req, network };
    if (req.workspace && !st.recentFolders.includes(req.workspace)) {
      st.recentFolders.unshift(req.workspace);
    }
    const begin = () => {
      if (!old) {
        h.state().sandboxes.push(sb);
        h.setSandboxState(sb, "creating");
      }
      job.sandbox = sb.id;
      job.name = sb.name;
    };
    if (phases.length === 1 || !official) {
      // The daemon downloads a template that is not an official one in
      // the create operation, so it has the sandbox from the start.
      begin();
      send(job);
    }
    const watch = () => {
      if (job.sandbox || !running(job)) {
        return;
      }
      if (job.phase === "create") {
        begin();
        send(job);
        return;
      }
      h.later(0, watch);
    };
    watch();
    const drop = () => {
      if (!running(job)) {
        if (job.state !== "succeeded" && job.sandbox && !old) {
          const s = h.state();
          s.sandboxes = s.sandboxes.filter((x) => x !== sb);
          h.setSandboxState(sb, "removed");
        }
        return;
      }
      h.later(10, drop);
    };
    drop();
    run(job, () => {
      if (!job.sandbox) {
        begin();
      }
      if (network && !old) {
        h.addNetworkRule(sb, network);
      }
      if (req.start === false) {
        h.setSandboxState(sb, "stopped");
      } else {
        h.startSandbox(sb);
      }
      end(job, "succeeded");
    });
    return job;
  };
  const buildTemplate = (name: string): Job => {
    h.needDaemon();
    const agent = Object.keys(officialNames).find((a) => officialNames[a] === name);
    if (!agent) {
      throw new MockError("invalid_argument", `unknown official template "${name}"`);
    }
    const st = h.state();
    const same = st.jobs.find((x) => running(x) && !x.cancelling && x.kind === "build" && x.official === name);
    if (same) {
      return same;
    }
    const phases = hasTemplate(st, baseImage) ? ["build"] : ["download", "build"];
    const job = add({ kind: "build" as Job["kind"], phases: phases as Job["phases"], agent, template: officialRef(name), official: name });
    run(job, () => end(job, "succeeded"));
    return job;
  };
  const pullTemplate = (ref: string): Job => {
    h.needDaemon();
    if (!ref) {
      throw new MockError("invalid_argument", "the template reference is not valid");
    }
    const job = add({ kind: "pull" as Job["kind"], phases: ["download"] as Job["phases"], template: ref });
    run(job, () => end(job, "succeeded"));
    return job;
  };

  return {
    CreateSandbox: createSandbox,
    BuildTemplate: buildTemplate,
    PullTemplate: pullTemplate,
    List: () => h.state().jobs,
    Cancel: (id: string) => {
      const j = find(id);
      if (running(j) && !j.cancelling) {
        j.cancelling = true;
        send(j);
      }
    },
    Retry: (id: string) => {
      const j = find(id);
      if (j.state !== "failed" && j.state !== "cancelled") {
        throw new MockError("conflict", "the job did not fail");
      }
      const st = h.state();
      const next = j.kind === "sandbox" ? createSandbox(st.jobRequests[id].req, st.jobRequests[id].network) : j.kind === "build" ? buildTemplate(j.official ?? "") : pullTemplate(j.template ?? "");
      st.jobs = st.jobs.filter((x) => x !== j);
      return next;
    },
    Dismiss: (id: string) => {
      const st = h.state();
      const j = st.jobs.find((x) => x.id === id);
      if (j && running(j)) {
        throw new MockError("conflict", "the job runs", "Cancel the job first.");
      }
      st.jobs = st.jobs.filter((x) => x !== j);
    },
  };
}
