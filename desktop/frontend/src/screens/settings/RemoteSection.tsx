// The Remote access part of the Settings screen: the remote socket for
// clients over SSH, the TLS listener, the HTTP listener and the API tokens of
// the daemon. The part shows them and can revoke a token. The Go side asks the user in a
// native dialog before it revokes a token. The app does not make tokens or
// client certificates: the user runs the sandpit command-line tool for
// that, so that no token value and no private key goes into the app. All
// text from the daemon shows through <Untrusted>.

import { useCallback, useEffect, useId, useRef, useState } from "react";
import { Ago } from "../../components/Ago.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { formatTime } from "../../lib/format.ts";
import { type api, SystemService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { RemoteCommands, sortTokens, tokenExpiry, tokenScopeBadge, TokenScopeText } from "./model.ts";
import { registerSection } from "./sections.ts";

/** OnOff shows a badge for a remote access that is on or off. */
function OnOff({ on, testId }: { on: boolean; testId: string }) {
  return on ? (
    <span className="badge ok" data-testid={testId} data-on="yes">
      On
    </span>
  ) : (
    <span className="badge" data-testid={testId} data-on="no">
      Off
    </span>
  );
}

function TokenRow({ token, busy, onRevoke }: { token: api.Token; busy: boolean; onRevoke: (t: api.Token) => void }) {
  const expiry = tokenExpiry(token, Date.now(), formatTime);
  const scope = String(token.scope ?? "");
  const roots = (token.roots ?? []).join(", ");
  return (
    <tr data-testid="remote-token" data-id={cleanText(token.id, 128)}>
      <td>
        <span className="mono">
          <Untrusted value={token.name} max={Limits.short} />
        </span>
        {token.ephemeral ? (
          <>
            {" "}
            <span className="badge" title="The daemon keeps this token in memory only. It stops when the daemon stops.">
              In memory
            </span>
          </>
        ) : null}
        {token.description ? (
          <div className="muted">
            <Untrusted value={token.description} max={Limits.message} />
          </div>
        ) : null}
      </td>
      <td>
        <span className={`badge ${tokenScopeBadge(scope)}`} title={TokenScopeText[scope]}>
          <Untrusted value={scope} max={32} empty="-" />
        </span>
      </td>
      <td data-testid="remote-token-expiry" data-expired={expiry.expired ? "yes" : "no"}>
        {expiry.expired ? (
          <>
            <span className="badge bad">Expired</span>{" "}
          </>
        ) : null}
        <span className="token-expiry">
          <Untrusted value={expiry.text} max={64} />
        </span>
      </td>
      <td>
        <Ago value={token.last_used_at} empty="Never" />
      </td>
      <td>
        <span className="cell-clip mono">
          <Untrusted value={roots} max={Limits.message} empty="-" />
        </span>
      </td>
      <td className="num">
        <button
          type="button"
          className="btn small danger"
          onClick={() => onRevoke(token)}
          disabled={busy}
          aria-label={`Revoke the token ${cleanText(token.name, 64)}`}
          data-testid="remote-token-revoke"
        >
          {busy ? "Revoking…" : "Revoke"}
        </button>
      </td>
    </tr>
  );
}

export function RemoteSection() {
  const ids = useId();
  const daemon = useDaemon();
  const [remote, setRemote] = useState<api.RemoteAccess | null>(null);
  const [remoteError, setRemoteError] = useState<AppError | null>(null);
  const [tokens, setTokens] = useState<api.Token[] | null>(null);
  const [tokensError, setTokensError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<AppError | null>(null);
  const [revoked, setRevoked] = useState<string | null>(null);
  const [busy, setBusy] = useState("");
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const [r, t] = await Promise.all([attempt(SystemService.RemoteAccess()), attempt(SystemService.Tokens())]);
    if (!live.current) {
      return;
    }
    setRemote(r.value ?? null);
    setRemoteError(r.error ?? null);
    setTokens(t.value ? sortTokens(t.value) : null);
    setTokensError(t.error ?? null);
  }, []);

  useEffect(() => {
    void load();
  }, [load, daemon.connected]);

  const revoke = async (t: api.Token) => {
    if (busy !== "") {
      return;
    }
    setBusy(t.id);
    setFailure(null);
    setRevoked(null);
    const r = await attempt(SystemService.RevokeToken(t.id));
    if (!live.current) {
      return;
    }
    if (r.error) {
      setFailure(r.error);
    } else if (r.value) {
      setRevoked(t.name);
    }
    await load();
    if (live.current) {
      setBusy("");
    }
  };

  const ssh = remote?.ssh;
  const tls = remote?.tls;
  const http = remote?.http;
  const list = tokens ?? [];

  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-remote">
      <h2 id={`${ids}-title`}>Remote access</h2>
      <p className="muted">
        Programs on other computers can use the daemon over SSH, over TLS, or through a tunnel to its HTTP listener. Each request from them needs an API token. This app itself
        connects only to the daemon of this user on this computer.
      </p>

      <ErrorNote error={remoteError} title="Cannot read the remote access" />
      {remote ? (
        <>
          <h3>SSH</h3>
          <dl className="settings-facts" data-testid="remote-ssh">
            <dt>Remote socket</dt>
            <dd>
              <OnOff on={!!ssh?.enabled} testId="remote-ssh-state" />
            </dd>
            {ssh?.socket ? (
              <>
                <dt>Path</dt>
                <dd className="mono">
                  <Untrusted value={ssh.socket} max={Limits.path} />
                </dd>
              </>
            ) : null}
          </dl>
          <p className="help">
            A client on another computer connects with <span className="mono">--host ssh://USER@HOST</span>. The daemon setting{" "}
            <span className="mono">remote.ssh</span> turns the remote socket on or off.
          </p>

          <h3>TLS</h3>
          <dl className="settings-facts" data-testid="remote-tls">
            <dt>Listener</dt>
            <dd>
              <OnOff on={!!tls?.enabled} testId="remote-tls-state" />
            </dd>
            {tls?.listen ? (
              <>
                <dt>Address</dt>
                <dd className="mono">
                  <Untrusted value={tls.listen} max={Limits.short} />
                </dd>
              </>
            ) : null}
            {tls?.names && tls.names.length > 0 ? (
              <>
                <dt>Names</dt>
                <dd className="mono">
                  <Untrusted value={tls.names.join(", ")} max={Limits.message} />
                </dd>
              </>
            ) : null}
            {tls?.ca_sha256 ? (
              <>
                <dt>CA fingerprint (SHA-256)</dt>
                <dd className="mono" data-testid="remote-tls-ca">
                  <Untrusted value={tls.ca_sha256} max={Limits.short} />
                </dd>
              </>
            ) : null}
            {tls?.server_not_after ? (
              <>
                <dt>Server certificate stops</dt>
                <dd>
                  <Untrusted value={formatTime(tls.server_not_after) || tls.server_not_after} max={64} />
                </dd>
              </>
            ) : null}
            {tls?.enabled ? (
              <>
                <dt>Certificates</dt>
                <dd data-testid="remote-tls-custom">
                  {tls.custom
                    ? "Your own certificate files (remote.tls settings). With your own client CA (remote.tls.client_ca_file), the daemon cannot make client certificates."
                    : "The daemon made its CA and the server certificate."}
                </dd>
              </>
            ) : null}
          </dl>
          <p className="help">
            A client on another computer connects with <span className="mono">--host tcp://HOST:PORT</span>, a client certificate and a token. The
            daemon settings <span className="mono">remote.tls.listen</span> and <span className="mono">remote.tls.names</span> turn the listener
            on. Compare the CA fingerprint with the fingerprint in the client bundle.
          </p>

          {http ? (
            <>
              <h3>HTTP</h3>
              <dl className="settings-facts" data-testid="remote-http">
                <dt>Listener</dt>
                <dd>
                  <OnOff on={http.enabled} testId="remote-http-state" />
                </dd>
                {http.listen ? (
                  <>
                    <dt>Address</dt>
                    <dd className="mono">
                      <Untrusted value={http.listen} max={Limits.short} />
                    </dd>
                  </>
                ) : null}
              </dl>
              <p className="help">
                The listener is only for programs on this computer, such as a tunnel or a reverse proxy. A client on another computer connects to
                the address of the tunnel with <span className="mono">--host https://HOST</span> and a token. The daemon setting{" "}
                <span className="mono">remote.http.listen</span> turns the listener on.
              </p>
            </>
          ) : null}
        </>
      ) : null}

      <h3>API tokens</h3>
      <p className="muted">The daemon keeps only a hash of each token, so the app cannot show a token value. A revoked token stops at once.</p>
      <ErrorNote error={failure} title="Cannot revoke the token" onDismiss={() => setFailure(null)} />
      {revoked !== null ? (
        <p className="settings-saved" role="status" data-testid="remote-token-note">
          Revoked the token <Untrusted value={revoked} max={Limits.short} />.
        </p>
      ) : null}
      {tokensError ? (
        <ErrorNote error={tokensError} title="Cannot list the tokens" />
      ) : (
        <div className="table-wrap">
          <table className="table" data-mid="4" data-testid="remote-tokens">
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Scope</th>
                <th scope="col">Expires</th>
                <th scope="col">Last use</th>
                <th scope="col">Roots</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.map((t) => (
                <TokenRow key={t.id} token={t} busy={busy === t.id} onRevoke={(x) => void revoke(x)} />
              ))}
              {list.length === 0 ? (
                <tr>
                  <td colSpan={6} className="empty">
                    {tokens === null ? "Loading…" : "The daemon has no API tokens."}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      )}

      <h3>Give access to another computer</h3>
      <p>
        The app does not make tokens or client certificates, so that no token value and no private key goes into the app. Run one of these
        commands in a terminal on this computer:
      </p>
      <dl className="settings-facts" data-testid="remote-commands">
        <dt>For a client over SSH</dt>
        <dd className="mono">{RemoteCommands.token}</dd>
        <dt>For a client over TLS</dt>
        <dd className="mono">{RemoteCommands.tlsClient}</dd>
      </dl>
      <p className="help">
        Replace NAME with a name for the token, and SCOPE with read, run or admin. The first command shows the token value once. The second
        command writes a bundle file with a client certificate and a token. Keep the token value and the bundle file secret.
      </p>
    </section>
  );
}

registerSection({ id: "remote", title: "Remote access", order: 15, component: RemoteSection });
