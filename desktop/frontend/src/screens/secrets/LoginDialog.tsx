// The OAuth sign-in dialog of a service. The daemon runs the login on the
// host and keeps the tokens there; the app never sees a token.
//
//   - browser: the app opens the sign-in page with AppService.OpenURL, which
//     checks the URL again and asks in a native dialog. The browser then
//     goes back to a loopback address of the daemon.
//   - manual: the app opens the page in the same way, and the user pastes
//     the code that the page shows. The code goes from the field straight
//     to SecretService.SubmitLoginCode.
//   - device: the app shows the code that the user types on the page of
//     the provider.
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
import { type api, AppService, SandboxService, SecretService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { byteLength, GlobalScope, loginMethods, MaxCode, MethodText, scopeLabel } from "./model.ts";
import { SecretField, type SecretFieldState, useSecretField } from "./SecretField.tsx";

export interface LoginDialogProps {
  service: api.Service;
  scopes: readonly string[];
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
  userCode: string;
  verificationURI: string;
  expiresAt: string;
}

export function LoginDialog({ service, scopes, onClose, onDone }: LoginDialogProps) {
  const ids = useId();
  const methods = loginMethods(service);
  const [method, setMethod] = useState<string>(methods[0] ?? "");
  const [scope, setScope] = useState(GlobalScope);
  const [phase, setPhase] = useState<Phase>("choose");
  const [login, setLogin] = useState<LoginView | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [openNote, setOpenNote] = useState("");
  const [account, setAccount] = useState("");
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
      const op = await SandboxService.Wait(id);
      if (!live.current || opRef.current !== id) {
        return;
      }
      opRef.current = "";
      setAccount(op?.login?.account_email ?? "");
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
    if (phase !== "choose" || !method) {
      return;
    }
    setPhase("starting");
    setError(null);
    setOpenNote("");
    setCodeSent(false);
    const r = await attempt(SecretService.Login(scope, service.name, method));
    if (!live.current) {
      if (r.value?.id) {
        void attempt(SecretService.CancelLogin(r.value.id));
      }
      return;
    }
    const op = r.value;
    if (r.error || !op) {
      setError(r.error ?? { code: "internal", message: "The daemon did not start the sign-in.", hint: "" });
      setPhase("choose");
      return;
    }
    const l = op.login;
    const view: LoginView = {
      opID: op.id,
      method: String(l?.method ?? method),
      authorizeURL: l?.authorize_url ?? "",
      userCode: l?.user_code ?? "",
      verificationURI: l?.verification_uri ?? "",
      expiresAt: l?.expires_at ?? "",
    };
    opRef.current = op.id;
    setLogin(view);
    setPhase("running");
    if ((view.method === "browser" || view.method === "manual") && view.authorizeURL) {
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
      setCodeProblem(c === "" ? "Paste the code that the page shows." : "The code is too long.");
      return;
    }
    setCodeProblem("");
    setSending(true);
    setError(null);
    const r = await attempt(SecretService.SubmitLoginCode(login.opID, c));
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
            <button type="submit" form={`${ids}-start`} className="btn primary" disabled={!method || phase === "starting"}>
              {phase === "starting" ? "Starting…" : "Sign in"}
            </button>
          </>
        );
      case "running":
        return (
          <button type="button" className="btn" onClick={close} data-testid="login-cancel">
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
      title="Sign in"
      onClose={close}
      beside={phase === "starting" || phase === "running" ? "never" : "unchanged"}
      testId="login-dialog"
      footer={footer}
    >
      <div className="secrets-form" data-phase={phase}>
        <p>
          Service <strong><Untrusted value={service.name} max={128} /></strong>
        </p>
        {phase === "choose" || phase === "starting" ? (
          <form id={`${ids}-start`} className="secrets-form" onSubmit={(e) => void start(e)}>
            {methods.length === 0 ? <p className="muted">This service has no sign-in. Set an API key.</p> : null}
            <fieldset className="secrets-methods">
              <legend>Method</legend>
              {methods.map((m) => (
                <label key={m} className="secrets-method">
                  <input
                    type="radio"
                    name={`${ids}-method`}
                    value={m}
                    checked={method === m}
                    onChange={() => setMethod(m)}
                    disabled={phase === "starting"}
                  />
                  <span>
                    <strong>{MethodText[m]?.label ?? m}</strong>
                    <span className="help">{MethodText[m]?.help ?? ""}</span>
                  </span>
                </label>
              ))}
            </fieldset>
            <div className="field">
              <label htmlFor={`${ids}-scope`}>Scope</label>
              <select
                id={`${ids}-scope`}
                className="input"
                value={scope}
                onChange={(e) => setScope(e.target.value)}
                disabled={phase === "starting"}
              >
                {scopes.map((s) => (
                  <option key={s} value={s}>
                    {scopeLabel(s)}
                  </option>
                ))}
              </select>
              <span className="help">Sandpit keeps the tokens on this computer. The sandboxes get placeholders.</span>
            </div>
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
          <div className="note info" role="status" data-testid="login-done">
            <p>
              You are signed in
              {account ? (
                <>
                  {" "}
                  as <strong><Untrusted value={account} max={256} /></strong>
                </>
              ) : null}
              . The sandboxes that use this service get the new login.
            </p>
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
    void attempt(SecretService.CancelLogin(id));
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
    <div className="secrets-form" data-testid="login-running" data-method={login.method}>
      {login.method === "device" ? (
        <>
          <p>Open the page of the provider on any device, and type this code:</p>
          <p className="secrets-code" data-testid="login-user-code">
            <Untrusted value={login.userCode} max={64} />
          </p>
          {login.verificationURI ? (
            <p>
              <button type="button" className="btn" onClick={() => onOpen(login.verificationURI)}>
                Open the page
              </button>{" "}
              <span className="mono">
                <Untrusted value={login.verificationURI} max={Limits.path} />
              </span>
            </p>
          ) : null}
        </>
      ) : (
        <>
          <p>
            {login.method === "manual"
              ? "Sign in on the page in your browser. Then copy the code that the page shows."
              : "Sign in on the page in your browser. Sandpit waits for the answer of the provider."}
          </p>
          {login.authorizeURL ? (
            <div className="secrets-url">
              <button type="button" className="btn" onClick={() => onOpen(login.authorizeURL)} data-testid="login-open">
                Open the sign-in page
              </button>
              <p className="help">If no page opens, open this address in a browser:</p>
              <p className="mono secrets-url-text" data-testid="login-url">
                <Untrusted value={login.authorizeURL} max={4096} />
              </p>
            </div>
          ) : null}
        </>
      )}
      {openNote ? <p className="muted">{openNote}</p> : null}
      {login.method === "manual" ? (
        codeSent ? (
          <p className="muted" role="status">
            Sandpit checks the code…
          </p>
        ) : (
          <form className="secrets-form" onSubmit={onCode}>
            <div className="field">
              <label htmlFor={`${ids}-code`}>Code</label>
              <div className="row">
                <SecretField id={`${ids}-code`} field={code} reveal testId="login-code" />
                <button type="submit" className="btn primary" disabled={!code.filled || sending}>
                  {sending ? "Sending…" : "Send the code"}
                </button>
              </div>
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
