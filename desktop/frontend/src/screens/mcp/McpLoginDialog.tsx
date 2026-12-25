// The OAuth sign-in dialog of a remote MCP server. The daemon runs the
// login on the host and keeps the tokens there; the app never sees a
// token.
//
//   - browser: the app opens the sign-in page with AppService.OpenURL,
//     which checks the URL again and asks in a native dialog. The browser
//     then goes back to a loopback address of the daemon.
//   - manual: the app opens the page in the same way. After the sign-in,
//     the user copies the address that the browser shows, and pastes it.
//     The answer goes from the field straight to McpService.SubmitLoginCode.
//
// The app waits for the end of the operation with SandboxService.Wait.
// Cancel, Escape and a close of the dialog cancel a login that did not end.

import { type FormEvent, type RefObject, useEffect, useId, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { type AppError, toAppError } from "../../lib/errors.ts";
import { formatTime } from "../../lib/format.ts";
import { AppService, McpService, type McpServer, SandboxService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { byteLength, MaxCode, scopeLabel } from "../secrets/model.ts";
import { SecretField, type SecretFieldState, useSecretField } from "../secrets/SecretField.tsx";

export interface McpLoginDialogProps {
  server: McpServer;
  onClose: () => void;
  /** onDone runs when the login completes. */
  onDone: () => void;
}

type Phase = "choose" | "starting" | "running" | "done" | "failed";

/** LoginView is what the dialog shows of a running login. */
interface LoginView {
  opID: string;
  method: string;
  authorizeURL: string;
  expiresAt: string;
}

const methods: { id: string; label: string; help: string }[] = [
  {
    id: "browser",
    label: "Sign in with the browser",
    help: "The browser opens the sign-in page of the server. After you sign in, the browser goes back to Sandpit. This method needs the daemon on this computer.",
  },
  {
    id: "manual",
    label: "Copy the address from the browser",
    help: "The browser opens the sign-in page. After you sign in, the browser shows an address that does not open. Copy that address and paste it here.",
  },
];

export function McpLoginDialog({ server, onClose, onDone }: McpLoginDialogProps) {
  const ids = useId();
  const [method, setMethod] = useState("browser");
  const [phase, setPhase] = useState<Phase>("choose");
  const [login, setLogin] = useState<LoginView | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [openNote, setOpenNote] = useState("");
  const [codeSent, setCodeSent] = useState(false);
  const [sending, setSending] = useState(false);
  const [codeProblem, setCodeProblem] = useState("");
  const code = useSecretField();
  // opRef is the ID of a login that did not end. A wait drops its answer
  // when opRef no longer has its ID.
  const opRef = useRef("");
  const live = useRef(true);
  const doneRef = useRef(onDone);
  useEffect(() => {
    doneRef.current = onDone;
  });

  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
      cancelLogin(opRef);
    };
  }, []);

  const openPage = async (url: string) => {
    setOpenNote("");
    const r = await attempt(AppService.OpenURL(url));
    if (!live.current) {
      return;
    }
    if (r.error) {
      setOpenNote(r.error.message);
    } else if (r.value === false) {
      setOpenNote("You did not open the page. Select the button to open it.");
    }
  };

  // wait waits for the end of the login. A cancel of the login ends the
  // wait on the daemon too, so the app does not cancel the call itself.
  const wait = async (id: string) => {
    try {
      await SandboxService.Wait(id);
      if (!live.current || opRef.current !== id) {
        return;
      }
      opRef.current = "";
      setPhase("done");
      doneRef.current();
    } catch (err) {
      if (!live.current || opRef.current !== id) {
        return;
      }
      opRef.current = "";
      setError(toAppError(err));
      setPhase("failed");
    }
  };

  const start = async (e: FormEvent) => {
    e.preventDefault();
    if (phase !== "choose") {
      return;
    }
    setPhase("starting");
    setError(null);
    setOpenNote("");
    setCodeSent(false);
    const r = await attempt(McpService.Login(server.scope, server.name, method));
    if (!live.current) {
      if (r.value?.id) {
        void attempt(McpService.CancelLogin(r.value.id));
      }
      return;
    }
    const op = r.value;
    if (r.error || !op) {
      setError(r.error ?? { code: "internal", message: "The daemon did not start the sign-in.", hint: "" });
      setPhase("choose");
      return;
    }
    const view: LoginView = {
      opID: op.id,
      method: String(op.login?.method ?? method),
      authorizeURL: op.login?.authorize_url ?? "",
      expiresAt: op.login?.expires_at ?? "",
    };
    opRef.current = op.id;
    setLogin(view);
    setPhase("running");
    if (view.authorizeURL) {
      void openPage(view.authorizeURL);
    }
    void wait(op.id);
  };

  const submitCode = async (e: FormEvent) => {
    e.preventDefault();
    if (!login || sending) {
      return;
    }
    // take() clears the field at once.
    const c = code.take().trim();
    if (c === "" || byteLength(c) > MaxCode) {
      setCodeProblem(c === "" ? "Paste the address that the browser shows." : "The answer is too long.");
      return;
    }
    setCodeProblem("");
    setSending(true);
    setError(null);
    const r = await attempt(McpService.SubmitLoginCode(login.opID, c));
    if (!live.current) {
      return;
    }
    setSending(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    setCodeSent(true);
  };

  // close cancels a login that did not end, and closes the dialog.
  const close = () => {
    cancelLogin(opRef);
    onClose();
  };

  const tryAgain = () => {
    setPhase("choose");
    setLogin(null);
    setError(null);
    setOpenNote("");
    setCodeSent(false);
    code.clear();
  };

  const footer = (() => {
    switch (phase) {
      case "choose":
      case "starting":
        return (
          <>
            <button type="button" className="btn" onClick={close}>
              Cancel
            </button>
            <button type="submit" form={`${ids}-start`} className="btn primary" disabled={phase === "starting"}>
              {phase === "starting" ? "Starting…" : "Sign in"}
            </button>
          </>
        );
      case "running":
        return (
          <button type="button" className="btn" onClick={close} data-testid="mcp-login-cancel">
            Cancel the sign-in
          </button>
        );
      case "done":
        return (
          <button type="button" className="btn primary" onClick={onClose} data-autofocus>
            Close
          </button>
        );
      case "failed":
        return (
          <>
            <button type="button" className="btn" onClick={onClose}>
              Close
            </button>
            <button type="button" className="btn primary" onClick={tryAgain}>
              Try again
            </button>
          </>
        );
    }
  })();

  return (
    <Modal
      title="Sign in to an MCP server"
      onClose={close}
      beside={phase === "starting" || phase === "running" ? "never" : "unchanged"}
      testId="mcp-login-dialog"
      footer={footer}
    >
      <div className="secrets-form" data-phase={phase}>
        <p>
          Server <strong><Untrusted value={server.name} max={64} /></strong> (
          <Untrusted value={scopeLabel(server.scope)} max={Limits.short} />)
        </p>
        <p className="mono cell-clip">
          <Untrusted value={server.url} max={Limits.path} />
        </p>
        {phase === "choose" || phase === "starting" ? (
          <form id={`${ids}-start`} className="secrets-form" onSubmit={(e) => void start(e)}>
            <fieldset className="secrets-methods">
              <legend>Method</legend>
              {methods.map((m) => (
                <label key={m.id} className="secrets-method">
                  <input
                    type="radio"
                    name={`${ids}-method`}
                    value={m.id}
                    checked={method === m.id}
                    onChange={() => setMethod(m.id)}
                    disabled={phase === "starting"}
                  />
                  <span>
                    <strong>{m.label}</strong>
                    <span className="help">{m.help}</span>
                  </span>
                </label>
              ))}
            </fieldset>
            <p className="help">Sandpit keeps the tokens on the host of the daemon. A sandbox never gets them.</p>
          </form>
        ) : null}
        {phase === "running" && login ? (
          <RunningLogin
            ids={ids}
            login={login}
            openNote={openNote}
            codeSent={codeSent}
            sending={sending}
            codeProblem={codeProblem}
            code={code}
            onOpen={(url) => void openPage(url)}
            onCode={(e) => void submitCode(e)}
          />
        ) : null}
        {phase === "done" ? (
          <div className="note info" role="status" data-testid="mcp-login-done">
            <p>You are signed in. The gateway uses the new login for the calls to this server.</p>
          </div>
        ) : null}
        <ErrorNote error={error} title={phase === "failed" ? "The sign-in did not complete" : "Cannot sign in"} />
      </div>
    </Modal>
  );
}

/** cancelLogin cancels the login of ref on the daemon, when it did not end. */
function cancelLogin(ref: RefObject<string>): void {
  const id = ref.current;
  ref.current = "";
  if (id) {
    void attempt(McpService.CancelLogin(id));
  }
}

interface RunningLoginProps {
  ids: string;
  login: LoginView;
  openNote: string;
  codeSent: boolean;
  sending: boolean;
  codeProblem: string;
  code: SecretFieldState;
  onOpen: (url: string) => void;
  onCode: (e: FormEvent) => void;
}

function RunningLogin({ ids, login, openNote, codeSent, sending, codeProblem, code, onOpen, onCode }: RunningLoginProps) {
  const expires = formatTime(login.expiresAt);
  return (
    <div className="secrets-form" data-testid="mcp-login-running" data-method={login.method}>
      <p>
        {login.method === "manual"
          ? "Sign in on the page in your browser. Then copy the full address from the address bar of the browser."
          : "Sign in on the page in your browser. Sandpit waits for the answer of the server."}
      </p>
      {login.authorizeURL ? (
        <div className="secrets-url">
          <button type="button" className="btn" onClick={() => onOpen(login.authorizeURL)} data-testid="mcp-login-open">
            Open the sign-in page
          </button>
          <p className="help">If no page opens, open this address in a browser:</p>
          <p className="mono secrets-url-text" data-testid="mcp-login-url">
            <Untrusted value={login.authorizeURL} max={4096} />
          </p>
        </div>
      ) : null}
      {openNote ? (
        <p className="muted">
          <Untrusted value={openNote} max={Limits.message} />
        </p>
      ) : null}
      {login.method === "manual" ? (
        codeSent ? (
          <p className="muted" role="status">
            Sandpit checks the answer…
          </p>
        ) : (
          <form className="secrets-form" onSubmit={onCode}>
            <div className="field">
              <label htmlFor={`${ids}-code`}>Address from the browser</label>
              <div className="row">
                <SecretField id={`${ids}-code`} field={code} testId="mcp-login-code" describedBy={`${ids}-code-help`} />
                <button type="submit" className="btn primary" disabled={!code.filled || sending}>
                  {sending ? "Sending…" : "Send"}
                </button>
              </div>
              <span className="help" id={`${ids}-code-help`}>
                Paste the full address, for example http://127.0.0.1:PORT/callback?code=…&amp;state=…. Sandpit does not show it.
              </span>
            </div>
            {codeProblem ? (
              <p className="secrets-problem" role="alert">
                {codeProblem}
              </p>
            ) : null}
          </form>
        )
      ) : (
        <p className="muted" role="status">
          Waiting for the sign-in…
        </p>
      )}
      {expires ? <p className="help">The sign-in stops at {expires}.</p> : null}
    </div>
  );
}
