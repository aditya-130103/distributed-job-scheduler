"use client";

import { useEffect, useRef, useState } from "react";
import { apiFetch } from "../lib/api";
import { useAccess } from "./AccessProvider";

type SigningKey = {
  id: string;
  state: "pending" | "active" | "retiring" | "revoked";
  created_at: string;
  activated_at: string | null;
  retire_at: string | null;
  revoked_at: string | null;
};
const button = "rounded-lg border px-3 py-2 text-sm disabled:opacity-50";

export default function WebhookKeys() {
  const { scope, applications } = useAccess();
  const [appID, setAppID] = useState("");
  const app = applications.find((candidate) => candidate.id === appID);
  return (
    <section className="space-y-5 rounded-xl border bg-white p-5">
      <div>
        <h2 className="text-lg font-semibold">Callback signing</h2>
        <p className="mt-1 text-sm text-gray-600">
          Let your application verify that completion and failure callbacks came
          from the scheduler. Set up your receiver before activating a signing
          key.
        </p>
      </div>
      <label className="block text-sm">
        Application
        <select
          aria-label="Callback application"
          className="mt-1 block w-full rounded-lg border p-2"
          value={appID}
          onChange={(event) => setAppID(event.target.value)}
        >
          <option value="">Choose an application</option>
          {applications.map((item) => (
            <option key={item.id} value={item.id}>
              {item.name}
              {item.enabled ? "" : " (disabled)"}
            </option>
          ))}
        </select>
      </label>
      {app && (
        <ApplicationKeys
          key={scope.teamID + ":" + app.id}
          teamID={scope.teamID}
          appID={app.id}
          enabled={app.enabled}
          csrf={scope.csrf}
        />
      )}
    </section>
  );
}

function ApplicationKeys({
  teamID,
  appID,
  enabled,
  csrf,
}: {
  teamID: string;
  appID: string;
  enabled: boolean;
  csrf: string;
}) {
  const base = `/teams/${teamID}/applications/${appID}/webhook-keys`;
  const [keys, setKeys] = useState<SigningKey[]>([]);
  const [loading, setLoading] = useState(true);
  const [loaded, setLoaded] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [secret, setSecret] = useState<{ id: string; secret: string } | null>(
    null,
  );
  const [confirm, setConfirm] = useState<{
    key: SigningKey;
    action: "activate" | "revoke";
  } | null>(null);
  const [overlap, setOverlap] = useState(60);
  const alive = useRef(false);
  const controller = useRef<AbortController | null>(null);
  useEffect(() => {
    alive.current = true;
    const abort = new AbortController();
    controller.current = abort;
    apiFetch<SigningKey[]>(base, { signal: abort.signal })
      .then((value) => {
        if (!abort.signal.aborted) {
          setKeys(value);
          setLoaded(true);
        }
      })
      .catch((reason) => {
        if (!abort.signal.aborted) setError(reason.message);
      })
      .finally(() => {
        if (!abort.signal.aborted) setLoading(false);
      });
    return () => {
      alive.current = false;
      abort.abort();
    };
  }, [base]);

  async function change(
    action: "stage" | "activate" | "revoke",
    key?: SigningKey,
  ) {
    if (busy) return;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const result = await apiFetch<{ id: string; secret: string } | undefined>(
        action === "stage"
          ? base
          : base + "/" + key!.id + (action === "activate" ? "/activate" : ""),
        {
          method: action === "revoke" ? "DELETE" : "POST",
          headers: { "X-CSRF-Token": csrf },
          signal: controller.current?.signal,
          ...(action === "activate"
            ? { body: JSON.stringify({ overlap_minutes: overlap }) }
            : {}),
        },
      );
      if (!alive.current) return;
      setConfirm(null);
      if (result?.secret) setSecret(result);
      else if (secret?.id === key?.id && action === "revoke") setSecret(null);
      setNotice(
        action === "stage"
          ? "Key staged. Save it in your receiver before activation."
          : action === "activate"
            ? "Signing key activated. New callback attempts use this key."
            : "Key revoked. Remove it from your receiver too.",
      );
      const updated = await apiFetch<SigningKey[]>(base, {
        signal: controller.current?.signal,
      });
      if (alive.current) {
        setKeys(updated);
        setLoaded(true);
      }
    } catch (reason) {
      if (alive.current) {
        setLoaded(false);
        setError(
          reason instanceof Error
            ? reason.message
            : "Change failed. Refresh key history before retrying.",
        );
      }
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  const active = keys.find((key) => key.state === "active");
  return (
    <div className="space-y-4">
      <ol className="list-inside list-decimal space-y-1 text-sm text-gray-600">
        <li>Stage a key and save its secret in your receiver.</li>
        <li>Configure signature verification and duplicate-event handling.</li>
        <li>
          Activate the key. During rotation, keep the old key until its
          retirement time.
        </li>
      </ol>
      {error && (
        <p role="alert" className="rounded-lg bg-red-50 p-3 text-red-700">
          {error}
        </p>
      )}
      {notice && (
        <p role="status" className="rounded-lg bg-green-50 p-3 text-green-700">
          {notice}
        </p>
      )}
      {loading ? (
        <p role="status">Loading signing keys…</p>
      ) : (
        <>
          {loaded && !active && (
            <p className="rounded-lg bg-amber-50 p-3 text-sm text-amber-900">
              No active signing key. New jobs with callbacks need an active key;
              existing callbacks wait for setup.
            </p>
          )}
          <button
            className={button + " bg-indigo-600 text-white"}
            disabled={
              !loaded ||
              busy ||
              !enabled ||
              keys.some((key) => key.state === "pending") ||
              !!secret
            }
            onClick={() => void change("stage")}
          >
            Stage signing key
          </button>
          {secret && (
            <div className="space-y-3 rounded-xl border border-amber-200 bg-amber-50 p-4">
              <h3 className="font-semibold">Save this signing secret now</h3>
              <p className="text-sm">
                Shown only once. Store it with this key ID in your receiver’s
                secret store. Leaving this application or tab clears the secret.
              </p>
              <p className="break-all text-xs">Key ID: {secret.id}</p>
              <pre
                aria-label="New callback signing secret"
                className="select-all whitespace-pre-wrap break-all text-xs"
              >
                {secret.secret}
              </pre>
              <div className="flex flex-wrap gap-3">
                <button
                  className={button}
                  onClick={() =>
                    navigator.clipboard
                      .writeText(
                        JSON.stringify(
                          { [secret.id]: { secret: secret.secret } },
                          null,
                          2,
                        ),
                      )
                      .then(() => {
                        if (alive.current)
                          setNotice("Receiver key configuration copied.");
                      })
                      .catch(() => {
                        if (alive.current)
                          setError(
                            "Select and copy the key ID and secret manually.",
                          );
                      })
                  }
                >
                  Copy receiver configuration
                </button>
                <button className={button} onClick={() => setSecret(null)}>
                  I have saved it
                </button>
              </div>
            </div>
          )}
          {confirm && (
            <div
              role="dialog"
              aria-label="Confirm callback key change"
              className="space-y-3 rounded-xl border border-amber-300 bg-amber-50 p-4"
            >
              <p className="text-sm">
                {confirm.action === "activate"
                  ? "Confirm your receiver has this key installed. New attempts will use it immediately. Keep the previous key during the overlap period."
                  : "Revoke this key? Revoking the active key pauses new callback sends until another is active. Remove it from your receiver to reject requests already in flight."}
              </p>
              {confirm.action === "activate" && (
                <label className="block text-sm">
                  Overlap in minutes
                  <input
                    type="number"
                    aria-label="Signing key overlap minutes"
                    min={5}
                    max={1440}
                    value={overlap}
                    disabled={busy}
                    onChange={(event) => setOverlap(Number(event.target.value))}
                    className="ml-2 rounded border p-2"
                  />
                </label>
              )}
              <div className="flex gap-3">
                <button
                  className={button}
                  disabled={
                    busy ||
                    (confirm.action === "activate" &&
                      (!Number.isInteger(overlap) ||
                        overlap < 5 ||
                        overlap > 1440))
                  }
                  onClick={() => void change(confirm.action, confirm.key)}
                >
                  {confirm.action === "activate"
                    ? "Receiver ready — activate"
                    : "Confirm revocation"}
                </button>
                <button
                  className={button}
                  disabled={busy}
                  onClick={() => setConfirm(null)}
                >
                  Cancel
                </button>
              </div>
            </div>
          )}
          {!loaded && (
            <p className="text-sm text-gray-600">
              Signing key status is unavailable. Reopen the Callbacks tab to
              refresh before making changes.
            </p>
          )}
          <div className="divide-y">
            {(loaded ? keys : []).map((key) => (
              <div
                key={key.id}
                className="flex flex-wrap items-center gap-3 py-4"
              >
                <div className="min-w-0 flex-1 space-y-1">
                  <p className="font-medium capitalize">{key.state}</p>
                  <p className="break-all font-mono text-xs text-gray-600">
                    {key.id}
                  </p>
                  <p className="text-xs text-gray-500">
                    Created {new Date(key.created_at).toLocaleString()}
                  </p>
                  {key.retire_at && (
                    <p className="text-sm text-amber-800">
                      Accept old signatures only until{" "}
                      {new Date(key.retire_at).toLocaleString()}. Set this
                      expiry in your receiver.
                    </p>
                  )}
                  {key.revoked_at && (
                    <p className="text-xs text-gray-500">
                      Revoked {new Date(key.revoked_at).toLocaleString()}
                    </p>
                  )}
                </div>
                {key.state === "pending" && (
                  <button
                    className={button}
                    disabled={busy || !enabled}
                    onClick={() => setConfirm({ key, action: "activate" })}
                  >
                    Activate
                  </button>
                )}
                {key.state !== "revoked" && (
                  <button
                    className={button + " text-red-700"}
                    disabled={busy}
                    onClick={() => setConfirm({ key, action: "revoke" })}
                  >
                    Revoke
                  </button>
                )}
              </div>
            ))}
          </div>
          <p className="text-xs text-gray-500">
            Latest 100 keys, with current keys first. Signing keys authenticate
            callbacks only. Destination approval and submission API keys are
            managed separately.
          </p>
        </>
      )}
    </div>
  );
}
