"use client";
import { useEffect, useState, useRef } from "react";
import Link from "next/link";
import { useAccess } from "../components/AccessProvider";
import { apiFetch } from "../lib/api";
import Navbar from "../components/Navbar";
import PersonPicker, { Person } from "../components/PersonPicker";
interface TeamRow {
  id: string;
  name: string;
  slug: string;
  enabled: boolean;
  owner_count: number;
}
export default function PlatformPage() {
  const { user, scope, refreshAccess } = useAccess();
  const [teams, setTeams] = useState<TeamRow[]>([]);
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  const [owner, setOwner] = useState<Person>({
    id: user.id,
    name: user.name,
    email: user.email,
  });
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    const c = new AbortController();
    if (user.platform_admin)
      apiFetch<TeamRow[]>("/platform/teams", { signal: c.signal })
        .then((v) => {
          if (!c.signal.aborted) setTeams(v);
        })
        .catch((e) => {
          if (!c.signal.aborted) setError(e.message);
        });
    return () => {
      alive.current = false;
      c.abort();
    };
  }, [user.platform_admin]);
  async function action(path: string, body: unknown) {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await apiFetch(path, {
        method: "POST",
        headers: { "X-CSRF-Token": scope.csrf },
        body: JSON.stringify(body),
      });
      if (!alive.current) return;
      setTeams(await apiFetch<TeamRow[]>("/platform/teams"));
      await refreshAccess();
      if (alive.current) setNotice("Team access saved.");
    } catch (e) {
      if (alive.current)
        setError(e instanceof Error ? e.message : "Action failed");
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  if (!user.platform_admin)
    return (
      <main className="p-8">Platform administrator access is required.</main>
    );
  return (
    <>
      <Navbar
        title="Platform teams"
        subtitle="Create teams and assign their first owner"
      />
      <main className="px-5 pb-8 sm:px-8 space-y-6 max-w-6xl w-full">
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
        <form
          className="surface p-6 space-y-5"
          onSubmit={(e) => {
            e.preventDefault();
            void action("/platform/teams", {
              name,
              slug,
              owner_user_id: owner.id,
            });
          }}
        >
          <div><h2 className="font-semibold text-lg">Create a team</h2><p className="mt-1 text-sm text-[#64716c]">Start with an accountable owner. They can add applications and members afterward.</p></div>
          <div className="grid sm:grid-cols-2 gap-4">
            <label className="text-sm">
              Team name
              <input
                required
                maxLength={100}
                aria-label="Team name"
                className="field block mt-1.5"
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </label>
            <label className="text-sm">
              Team slug
              <input
                required
                pattern="[a-z0-9][a-z0-9-]{0,62}"
                aria-label="Team slug"
                className="field block mt-1.5"
                value={slug}
                onChange={(e) => setSlug(e.target.value)}
              />
            </label>
          </div>
          <div className="rounded-xl border border-[#cfe4da] bg-[#edf7f2] p-4">
            <p className="text-sm">
              First owner: <strong>{owner.name || owner.email}</strong> ·{" "}
              {owner.email}
            </p>
            <button
              type="button"
              className="text-xs font-semibold text-[#256b55] underline mt-2"
              onClick={() =>
                setOwner({ id: user.id, name: user.name, email: user.email })
              }
            >
              Assign me
            </button>
          </div>
          <PersonPicker onSelect={setOwner} />
          <button
            disabled={busy}
            className="primary-action px-4 py-2.5"
          >
            {busy ? "Saving…" : "Create team"}
          </button>
        </form>
        <section className="surface p-6">
          <h2 className="font-semibold mb-3">
            Team directory{" "}
            <span className="text-gray-500 text-sm font-normal">
              (up to 100)
            </span>
          </h2>
          {teams.length === 0 ? (
            <p className="text-gray-500">
              No teams yet. Create the first team above.
            </p>
          ) : (
            <div className="divide-y">
              {teams.map((team) => (
                <div
                  key={team.id}
                  className="py-4 flex flex-wrap items-center gap-3"
                >
                  <span className="font-medium">{team.name}</span>
                  <span className="text-sm text-gray-500">
                    {team.slug} · {team.owner_count} owners
                    {team.enabled ? "" : " · disabled"}
                  </span>
                  {team.owner_count === 0 && team.enabled ? (
                    <button
                      type="button"
                      disabled={busy}
                      className="ml-auto border rounded-lg p-2 text-sm"
                      onClick={() =>
                        action(`/platform/teams/${team.id}/first-owner`, {
                          user_id: owner.id,
                        })
                      }
                    >
                      Assign {owner.name || owner.email} as first owner
                    </button>
                  ) : (
                    <Link
                      href={`/?team_id=${team.id}`}
                      className="secondary-action ml-auto px-3 py-2 text-sm"
                    >
                      Open team
                    </Link>
                  )}
                </div>
              ))}
            </div>
          )}
          <p className="text-sm text-gray-500 mt-4">
            Job access follows your team membership. Platform administration
            alone does not grant access to job data.
          </p>
        </section>
      </main>
    </>
  );
}
