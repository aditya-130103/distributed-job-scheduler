"use client";
import { useEffect, useState, useRef } from "react";
import { apiFetch } from "../lib/api";
import { useAccess } from "../components/AccessProvider";
import WebhookKeys from "../components/WebhookKeys";
import Navbar from "../components/Navbar";
import PersonPicker, { Person } from "../components/PersonPicker";
import AuditHistory, { AuditEvent } from "../components/AuditHistory";
type Role = "viewer" | "operator" | "owner";
interface Member extends Person {
  role: Role;
  enabled: boolean;
}
interface Key {
  id: string;
  name: string;
  created_at: string;
  expires_at: string;
  revoked_at: string | null;
}
export default function SettingsPage() {
  const { scope, team, applications, canManage, refreshAccess } = useAccess();
  const base = `/teams/${scope.teamID}`;
  const [tab, setTab] = useState("applications");
  const [members, setMembers] = useState<Member[]>([]);
  const [audit, setAudit] = useState<AuditEvent[]>([]);
  const [auditLoading, setAuditLoading] = useState(true);
  const [auditError, setAuditError] = useState(false);
  const [keys, setKeys] = useState<Key[]>([]);
  const [appID, setAppID] = useState("");
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  const [keyName, setKeyName] = useState("");
  const [days, setDays] = useState(90);
  const [person, setPerson] = useState<Person | null>(null);
  const [role, setRole] = useState<Role>("viewer");
  const [secret, setSecret] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [confirmation, setConfirmation] = useState<{
    label: string;
    path: string;
    method: string;
    body?: unknown;
  } | null>(null);
  const alive = useRef(true);
  const revision = useRef(0);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  useEffect(() => {
    const c = new AbortController();
    if (!canManage) return;
    Promise.all([
      apiFetch<Member[]>(base + "/members", { signal: c.signal }),
      apiFetch<AuditEvent[]>(base + "/audit", { signal: c.signal }),
    ])
      .then(([m, a]) => {
        if (!c.signal.aborted) {
          setMembers(m);
          setAudit(a);
          setAuditError(false);
        }
      })
      .catch((e) => {
        if (!c.signal.aborted) {
          setError(e.message);
          setAuditError(true);
        }
      })
      .finally(() => {
        if (!c.signal.aborted) setAuditLoading(false);
      });
    return () => c.abort();
  }, [base, canManage, tab]);
  useEffect(() => {
    if (!appID || !canManage) return;
    const c = new AbortController();
    apiFetch<Key[]>(`${base}/applications/${appID}/keys`, { signal: c.signal })
      .then((v) => {
        if (!c.signal.aborted) setKeys(v);
      })
      .catch((e) => {
        if (!c.signal.aborted) setError(e.message);
      });
    return () => c.abort();
  }, [base, appID, canManage]);
  async function action(path: string, method: string, body?: unknown) {
    const version = revision.current;
    setBusy(true);
    setError("");
    setNotice("");
    setSecret("");
    try {
      const result = await apiFetch<{ api_key?: string } | undefined>(path, {
        method,
        headers: { "X-CSRF-Token": scope.csrf },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
      if (!alive.current || version !== revision.current) return;
      setConfirmation(null);
      setNotice("Change saved.");
      if (result?.api_key) setSecret(result.api_key);
      await refreshAccess();
      const [m, a] = await Promise.all([
        apiFetch<Member[]>(base + "/members"),
        apiFetch<AuditEvent[]>(base + "/audit"),
      ]);
      if (!alive.current || version !== revision.current) return;
      setMembers(m);
      setAudit(a);
      setAuditError(false);
      if (appID) {
        const k = await apiFetch<Key[]>(`${base}/applications/${appID}/keys`);
        if (alive.current && version === revision.current) setKeys(k);
      }
    } catch (e) {
      if (alive.current && version === revision.current)
        setError(e instanceof Error ? e.message : "Action failed");
    } finally {
      if (alive.current && version === revision.current) setBusy(false);
    }
  }
  if (!canManage)
    return (
      <main className="p-8">
        A team owner can manage applications, members and keys.
      </main>
    );
  const input = "field block mt-1.5";
  return (
    <>
      <Navbar
        title={`${team?.name} settings`}
        subtitle="Manage applications, access and credentials"
      />
      <main className="px-5 pb-8 sm:px-8 space-y-5 max-w-6xl w-full">
        <nav aria-label="Team settings" className="inline-flex flex-wrap gap-1 rounded-2xl border border-[#e3e9e6] bg-white p-1.5 shadow-sm">
          {["applications", "members", "keys", "callbacks", "audit"].map(
            (item) => (
              <button
                key={item}
                aria-pressed={tab === item}
                disabled={busy}
                onClick={() => {
                  revision.current++;
                  setTab(item);
                  setSecret("");
                  setConfirmation(null);
                  setNotice("");
                  setError("");
                }}
                className={`rounded-xl px-4 py-2 text-sm font-semibold transition-colors ${tab === item ? "bg-[#256b55] text-white shadow-sm" : "text-[#64716c] hover:bg-[#f2f7f4] hover:text-[#24322d]"}`}
              >
                {item === "audit"
                  ? "Access history"
                  : item[0].toUpperCase() + item.slice(1)}
              </button>
            ),
          )}
        </nav>
        {error && (
          <p role="alert" className="bg-red-50 text-red-700 rounded-lg p-3">
            {error}
          </p>
        )}
        {notice && (
          <p
            role="status"
            className="bg-green-50 text-green-700 rounded-lg p-3"
          >
            {notice}
          </p>
        )}
        {confirmation && (
          <div
            role="dialog"
            aria-label="Confirm change"
            className="border border-amber-300 bg-amber-50 p-4 rounded-xl space-y-3"
          >
            <p>{confirmation.label}</p>
            <div className="flex gap-2">
              <button
                disabled={busy}
                className="bg-red-600 text-white px-4 py-2 rounded-lg"
                onClick={() =>
                  action(
                    confirmation.path,
                    confirmation.method,
                    confirmation.body,
                  )
                }
              >
                Confirm
              </button>
              <button
                disabled={busy}
                className="border px-4 py-2 rounded-lg"
                onClick={() => setConfirmation(null)}
              >
                Keep current access
              </button>
            </div>
          </div>
        )}
        {tab === "callbacks" && <WebhookKeys key={scope.teamID} />}
        {tab === "applications" && (
          <section className="surface p-6 space-y-6">
            <div><h2 className="font-semibold text-lg">Applications</h2><p className="mt-1 text-sm text-[#64716c]">Register the services that submit and own jobs.</p></div>
            <form
              className="flex flex-wrap items-end gap-3"
              onSubmit={(e) => {
                e.preventDefault();
                void action(base + "/applications", "POST", { name, slug });
              }}
            >
              <label className="text-sm">
                Name
                <input
                  required
                  maxLength={100}
                  aria-label="Application name"
                  className={input}
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
              </label>
              <label className="text-sm">
                Slug
                <input
                  required
                  pattern="[a-z0-9][a-z0-9-]{0,62}"
                  aria-label="Application slug"
                  className={input}
                  value={slug}
                  onChange={(e) => setSlug(e.target.value)}
                />
              </label>
              <button
                disabled={busy}
                className="primary-action px-4 py-2.5"
              >
                Create application
              </button>
            </form>
            <div className="divide-y">
              {applications.map((app) => (
                <div key={app.id} className="flex items-center gap-3 py-4">
                  <span className="grid h-9 w-9 place-items-center rounded-xl bg-[#e9f5f0] text-sm font-bold text-[#256b55]">{app.name.slice(0,1).toUpperCase()}</span>
                  <strong className="text-sm">{app.name}</strong>
                  <span className={`rounded-full px-2.5 py-1 text-xs font-semibold ${app.enabled ? "bg-emerald-50 text-emerald-700" : "bg-gray-100 text-gray-500"}`}>
                    {app.enabled ? "Enabled" : "Disabled"}
                  </span>
                  <button
                    disabled={busy}
                    className="secondary-action ml-auto px-3 py-1.5 text-sm"
                    onClick={() =>
                      setConfirmation({
                        label: app.enabled
                          ? `Disable ${app.name}? Its keys and new submissions stop working. Existing jobs and history remain.`
                          : `Enable ${app.name}? Unexpired, unrevoked keys will work again.`,
                        path: `${base}/applications/${app.id}`,
                        method: "PATCH",
                        body: { enabled: !app.enabled },
                      })
                    }
                  >
                    {app.enabled ? "Disable" : "Enable"}
                  </button>
                </div>
              ))}
            </div>
          </section>
        )}
        {tab === "members" && (
          <section className="surface p-6 space-y-5">
            <h2 className="font-semibold text-lg">
              Members{" "}
              <span className="font-normal text-sm text-gray-500">
                (up to 200)
              </span>
            </h2>
            <PersonPicker teamID={scope.teamID} onSelect={setPerson} />
            {person && (
              <div className="flex gap-3 items-center">
                <span>{person.name || person.email}</span>
                <select
                  aria-label="New member role"
                  className="border rounded p-2"
                  value={role}
                  onChange={(e) => setRole(e.target.value as Role)}
                >
                  {["viewer", "operator", "owner"].map((r) => (
                    <option key={r}>{r}</option>
                  ))}
                </select>
                <button
                  disabled={busy}
                  className="bg-indigo-600 text-white px-4 py-2 rounded-lg"
                  onClick={() =>
                    action(base + "/members", "PUT", {
                      user_id: person.id,
                      role,
                    })
                  }
                >
                  Save membership
                </button>
              </div>
            )}
            <p className="text-sm text-gray-500">
              Owners manage team access and keys. Operators manage jobs. Viewers
              can read jobs. At least one enabled owner must remain.
            </p>
            <div className="divide-y">
              {members.map((member) => (
                <div
                  key={member.id}
                  className="flex flex-wrap items-center gap-3 py-3"
                >
                  <div className="mr-auto">
                    <strong>{member.name || member.email}</strong>
                    <p className="text-xs text-gray-500">
                      {member.email}
                      {member.enabled ? "" : " · account disabled"}
                    </p>
                  </div>
                  <select
                    aria-label={`Role for ${member.email}`}
                    disabled={busy}
                    className="border rounded p-2"
                    value={member.role}
                    onChange={(e) =>
                      setConfirmation({
                        label: `Change ${member.name || member.email} to ${e.target.value}?`,
                        path: base + "/members",
                        method: "PUT",
                        body: { user_id: member.id, role: e.target.value },
                      })
                    }
                  >
                    {["viewer", "operator", "owner"].map((r) => (
                      <option key={r}>{r}</option>
                    ))}
                  </select>
                  <button
                    disabled={busy}
                    className="text-red-700 border rounded px-3 py-2 text-sm"
                    onClick={() =>
                      setConfirmation({
                        label: `Remove ${member.name || member.email} from this team?`,
                        path: `${base}/members/${member.id}`,
                        method: "DELETE",
                      })
                    }
                  >
                    Remove
                  </button>
                </div>
              ))}
            </div>
          </section>
        )}
        {tab === "keys" && (
          <section className="bg-white border rounded-xl p-5 space-y-5">
            <h2 className="font-semibold text-lg">Application keys</h2>
            <label className="block text-sm">
              Application
              <select
                aria-label="Key application"
                disabled={busy}
                value={appID}
                className={input}
                onChange={(e) => {
                  revision.current++;
                  setAppID(e.target.value);
                  setKeys([]);
                  setSecret("");
                  setConfirmation(null);
                }}
              >
                <option value="">Choose an application</option>
                {applications.map((app) => (
                  <option key={app.id} value={app.id}>
                    {app.name}
                    {app.enabled ? "" : " (disabled)"}
                  </option>
                ))}
              </select>
            </label>
            {appID && (
              <>
                <form
                  className="flex flex-wrap gap-3 items-end"
                  onSubmit={(e) => {
                    e.preventDefault();
                    void action(`${base}/applications/${appID}/keys`, "POST", {
                      name: keyName,
                      days,
                    });
                  }}
                >
                  <label className="text-sm">
                    Key name
                    <input
                      required
                      maxLength={100}
                      aria-label="Key name"
                      className={input}
                      value={keyName}
                      onChange={(e) => setKeyName(e.target.value)}
                    />
                  </label>
                  <label className="text-sm">
                    Expires in days
                    <input
                      required
                      min={1}
                      max={365}
                      type="number"
                      aria-label="Key expiry days"
                      className={input}
                      value={days}
                      onChange={(e) => setDays(Number(e.target.value))}
                    />
                  </label>
                  <button
                    disabled={
                      busy || !applications.find((a) => a.id === appID)?.enabled
                    }
                    className="bg-indigo-600 text-white px-4 py-2 rounded-lg disabled:opacity-50"
                  >
                    Generate key
                  </button>
                </form>
                {secret && (
                  <div className="bg-amber-50 border border-amber-200 rounded-xl p-4 space-y-3">
                    <h3 className="font-semibold">Copy this key now</h3>
                    <p className="text-sm">
                      This is the only time the full key is displayed. Store it
                      in your application’s secret store.
                    </p>
                    <pre
                      aria-label="New API key"
                      className="text-xs whitespace-pre-wrap break-all select-all"
                    >
                      {secret}
                    </pre>
                    <div className="flex gap-3">
                      <button
                        className="underline"
                        onClick={() =>
                          navigator.clipboard
                            .writeText(secret)
                            .then(() => setNotice("Key copied."))
                            .catch(() =>
                              setError("Select and copy the key manually."),
                            )
                        }
                      >
                        Copy key
                      </button>
                      <button
                        className="underline"
                        onClick={() => setSecret("")}
                      >
                        I have saved it
                      </button>
                    </div>
                  </div>
                )}
                <p className="text-sm text-gray-500">
                  To rotate: generate a replacement, update your application,
                  verify it works, then revoke the old key. Keys only access
                  this application.
                </p>
                <div className="divide-y">
                  {keys.map((key) => (
                    <div
                      key={key.id}
                      className="py-3 flex flex-wrap gap-3 items-center"
                    >
                      <div className="mr-auto">
                        <strong>{key.name}</strong>
                        <p className="text-xs text-gray-500">
                          Key ID: {key.id} · Expires{" "}
                          {new Date(key.expires_at).toLocaleString()}
                        </p>
                      </div>
                      <span className="text-sm">
                        {key.revoked_at ? "Revoked" : "Issued"}
                      </span>
                      {!key.revoked_at && (
                        <button
                          disabled={busy}
                          className="text-red-700 border px-3 py-2 rounded-lg"
                          onClick={() =>
                            setConfirmation({
                              label: `Revoke ${key.name}? Applications using it will lose access immediately.`,
                              path: `${base}/applications/${appID}/keys/${key.id}`,
                              method: "DELETE",
                            })
                          }
                        >
                          Revoke
                        </button>
                      )}
                    </div>
                  ))}
                </div>
                <p className="text-xs text-gray-500">
                  Showing the latest 100 keys. Revoked and expired keys cannot
                  authenticate.
                </p>
              </>
            )}
          </section>
        )}
        {tab === "audit" && (
          <AuditHistory
            events={audit}
            teamName={team?.name ?? "this"}
            loading={auditLoading}
            unavailable={auditError}
          />
        )}
      </main>
    </>
  );
}
