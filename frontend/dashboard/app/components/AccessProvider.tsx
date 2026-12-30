"use client";
import {
  createContext,
  useContext,
  useEffect,
  useMemo,
  useState,
  Fragment,
  useRef,
} from "react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import Link from "next/link";
import { apiFetch, Scope } from "../lib/api";
import Sidebar from "./Sidebar";
interface User {
  id: string;
  name: string;
  email: string;
  csrf_token: string;
  platform_admin: boolean;
  email_verified: boolean;
  execution_policy?: { shell_enabled: boolean; allowed_origins: string[] };
}
interface Team {
  id: string;
  name: string;
  role: "viewer" | "operator" | "owner";
}
interface Application {
  id: string;
  name: string;
  enabled: boolean;
}
interface Access {
  scope: Scope;
  team: Team | null;
  user: User;
  canManage: boolean;
  refreshAccess: () => Promise<void>;
  applications: Application[];
  canWrite: boolean;
}
const AccessContext = createContext<Access | null>(null);
export function useAccess() {
  const value = useContext(AccessContext);
  if (!value) throw new Error("Team access is unavailable");
  return value;
}
export default function AccessProvider({
  children,
}: {
  children: React.ReactNode;
}) {
  const [user, setUser] = useState<User | null>(null);
  const [teams, setTeams] = useState<Team[]>([]);
  const [appState, setAppState] = useState<{
    teamID: string;
    applications: Application[];
  }>({ teamID: "", applications: [] });
  const [selectedTeam, setTeamID] = useState("");
  const [appSelection, setApplication] = useState({ teamID: "", id: "" });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const router = useRouter();
  const pathname = usePathname();
  const search = useSearchParams();
  const teamID = search.get("team_id") ?? selectedTeam;
  const applicationID = appSelection.teamID === teamID ? appSelection.id : "";
  const currentTeam = useRef(teamID);
  useEffect(() => {
    currentTeam.current = teamID;
  }, [teamID]);
  const appsReady = appState.teamID === teamID;
  const applications = appsReady ? appState.applications : [];
  useEffect(() => {
    const controller = new AbortController();
    const expired = () => {
      setUser(null);
      setTeams([]);
      setTeamID("");
      setAppState({ teamID: "", applications: [] });
      setError("Please sign in again.");
    };
    const refreshMemberships = () => {
      apiFetch<Team[]>("/teams", { signal: controller.signal })
        .then((value) => {
          if (!controller.signal.aborted) setTeams(value);
        })
        .catch(() => {});
    };
    window.addEventListener("scheduler-session-expired", expired);
    window.addEventListener("scheduler-access-changed", refreshMemberships);
    (async () => {
      try {
        const identity = await apiFetch<User>("/me", {
          signal: controller.signal,
        });
        const memberships = await apiFetch<Team[]>("/teams", {
          signal: controller.signal,
        });
        if (controller.signal.aborted) return;
        setUser(identity);
        setTeams(memberships);
        const saved = sessionStorage.getItem("scheduler-team");
        setTeamID(
          memberships.find((t) => t.id === saved)?.id ??
            memberships[0]?.id ??
            "",
        );
      } catch (e) {
        if (!controller.signal.aborted)
          setError(e instanceof Error ? e.message : "Unable to load access");
      } finally {
        if (!controller.signal.aborted) setLoading(false);
      }
    })();
    return () => {
      controller.abort();
      window.removeEventListener("scheduler-session-expired", expired);
      window.removeEventListener(
        "scheduler-access-changed",
        refreshMemberships,
      );
    };
  }, []);
  useEffect(() => {
    if (!teamID) return;
    const controller = new AbortController();
    apiFetch<Application[]>(`/teams/${teamID}/applications`, {
      signal: controller.signal,
    })
      .then((apps) => {
        if (!controller.signal.aborted) {
          setAppState({ teamID, applications: apps });
          setError("");
        }
      })
      .catch((e) => {
        if (!controller.signal.aborted)
          setError(
            e instanceof Error ? e.message : "Unable to load applications",
          );
      });
    return () => controller.abort();
  }, [teamID]);
  const team = teams.find((t) => t.id === teamID);
  const scope = useMemo(
    () => ({ teamID, applicationID, csrf: user?.csrf_token ?? "" }),
    [teamID, applicationID, user?.csrf_token],
  );
  async function refreshAccess() {
    const memberships = await apiFetch<Team[]>("/teams");
    setTeams(memberships);
    if (
      currentTeam.current === teamID &&
      teamID &&
      memberships.some((t) => t.id === teamID)
    ) {
      const apps = await apiFetch<Application[]>(
        `/teams/${teamID}/applications`,
      );
      if (currentTeam.current === teamID)
        setAppState({ teamID, applications: apps });
    }
  }
  async function logout() {
    try {
      await apiFetch("/auth/logout", {
        method: "POST",
        headers: { "X-CSRF-Token": scope.csrf },
      });
      window.location.assign("/");
    } catch (e) {
      setError(e instanceof Error ? e.message : "Logout failed");
    }
  }
  if (loading) return <main className="p-12">Loading your access…</main>;
  if (!user)
    return (
      <main className="m-auto max-w-lg p-12 space-y-6">
        <h1 className="text-2xl font-semibold">Job Scheduler</h1>
        <p>Sign in to view and manage your team’s jobs.</p>
        {error && <p className="text-sm text-gray-600">{error}</p>}
        <button
          className="inline-block rounded-lg bg-indigo-600 px-5 py-3 text-white"
          onClick={() => window.location.assign("/api/auth/login")}
        >
          Sign in
        </button>
      </main>
    );
  return (
    <div className="flex min-h-screen flex-col">
      <div className="flex flex-wrap items-center gap-4 bg-white border-b p-4">
        <span>{user.name || user.email || "Signed in"}</span>
        <label>
          Team{" "}
          <select
            aria-label="Team"
            className="border rounded p-2"
            value={teamID}
            onChange={(e) => {
              setApplication({ teamID: e.target.value, id: "" });
              setTeamID(e.target.value);
              sessionStorage.setItem("scheduler-team", e.target.value);
              router.push(`/?team_id=${e.target.value}`);
            }}
          >
            {teams.map((t) => (
              <option key={t.id} value={t.id}>
                {t.name}
              </option>
            ))}
          </select>
        </label>
        {team && (
          <label>
            Application{" "}
            <select
              aria-label="Application"
              className="border rounded p-2"
              value={applicationID}
              onChange={(e) => {
                setApplication({ teamID, id: e.target.value });
                router.push(`/?team_id=${teamID}`);
              }}
            >
              <option value="">All applications</option>
              {applications.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                  {a.enabled ? "" : " (disabled)"}
                </option>
              ))}
            </select>
          </label>
        )}
        {team && <span className="text-sm text-gray-500">{team.role}</span>}
        <button onClick={logout} className="ml-auto underline">
          Sign out
        </button>
      </div>
      {error && (
        <p role="alert" className="p-4 text-red-700">
          {error}
        </p>
      )}
      <AccessContext.Provider
        value={{
          scope,
          team: team ?? null,
          user,
          applications,
          canWrite: team?.role === "operator" || team?.role === "owner",
          canManage: team?.role === "owner",
          refreshAccess,
        }}
      >
        <div className="flex flex-1">
          <Sidebar />
          <div className="flex-1 flex flex-col min-w-0">
            {pathname.startsWith("/platform") && user.platform_admin ? (
              children
            ) : !team ? (
              <main className="p-10 space-y-3">
                <h1 className="text-xl font-semibold">No team access yet</h1>
                <p>
                  Your identity is registered. Ask a team owner to add you using
                  your verified email.
                </p>
                <p>
                  {user.email || "No email supplied by your identity provider."}
                </p>
                {!user.email_verified && (
                  <p>
                    Verify your email with your identity provider before a team
                    owner can find your account.
                  </p>
                )}
                {user.platform_admin && (
                  <Link className="text-indigo-600 underline" href="/platform">
                    Manage platform teams
                  </Link>
                )}
              </main>
            ) : !appsReady ? (
              <p className="p-10">Loading applications…</p>
            ) : (
              <Fragment
                key={`${user.id}:${teamID}:${applicationID}:${pathname}`}
              >
                {children}
              </Fragment>
            )}
          </div>
        </div>
      </AccessContext.Provider>
    </div>
  );
}
