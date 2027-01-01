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
import { LogOut, ShieldCheck, UsersRound } from "lucide-react";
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
  const initialized = useRef(false);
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
      if (initialized.current) setError("Please sign in again.");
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
        if (!controller.signal.aborted) {
          const message = e instanceof Error ? e.message : "Unable to load access";
          setError(message === "authentication required" ? "" : message);
        }
      } finally {
        if (!controller.signal.aborted) {
          initialized.current = true;
          setLoading(false);
        }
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
      router.push("/");
    } catch (e) {
      setError(e instanceof Error ? e.message : "Logout failed");
    }
  }
  if (loading) return <main className="min-h-screen grid place-items-center text-sm text-[#64716c]">Loading your workspace…</main>;
  if (!user)
    return (
      <main className="min-h-screen grid lg:grid-cols-[1.05fr_.95fr] bg-[#f5f7f5]">
        <section className="hidden lg:flex flex-col justify-between bg-[#10231d] text-white p-12 xl:p-16 relative overflow-hidden">
          <div className="absolute -right-32 -top-32 h-96 w-96 rounded-full bg-[#4b9478]/20 blur-3xl" />
          <div className="relative flex items-center gap-3 font-semibold"><span className="grid h-10 w-10 place-items-center rounded-xl bg-[#d8f3e7] text-[#174c3c]"><ShieldCheck size={20} /></span>Scheduler</div>
          <div className="relative max-w-xl">
            <p className="text-sm font-medium text-[#90b7a7] uppercase tracking-[.18em]">Operations console</p>
            <h1 className="mt-5 text-5xl xl:text-6xl font-semibold tracking-[-.045em] leading-[1.05]">Durable jobs, clearly operated.</h1>
            <p className="mt-6 max-w-lg text-lg leading-8 text-[#b8cac3]">Submit work, follow every attempt, and manage team access from one focused workspace.</p>
          </div>
          <p className="relative text-xs text-[#789087]">OIDC login · scoped access · audited changes</p>
        </section>
        <section className="flex items-center justify-center p-6 sm:p-12">
          <div className="surface w-full max-w-md p-8 sm:p-10">
            <div className="grid h-12 w-12 place-items-center rounded-2xl bg-[#e9f5f0] text-[#256b55] lg:hidden"><ShieldCheck size={24} /></div>
            <p className="mt-6 text-sm font-semibold text-[#256b55]">Welcome back</p>
            <h2 className="mt-2 text-3xl font-semibold tracking-[-.03em] text-[#15211d]">Sign in to Scheduler</h2>
            <p className="mt-3 text-sm leading-6 text-[#64716c]">Use your organization identity to view the teams and applications assigned to you.</p>
            {error && <p role="alert" className="mt-5 rounded-xl bg-red-50 p-3 text-sm text-red-700">{error}</p>}
            <button className="primary-action mt-8 w-full px-5 py-3" onClick={() => router.push("/api/auth/login")}>Continue with identity provider</button>
            <p className="mt-5 text-center text-xs text-[#87928e]">Your password is handled by the identity provider.</p>
          </div>
        </section>
      </main>
    );
  return (
    <div className="flex min-h-screen flex-col">
      <div className="flex min-h-[72px] flex-wrap items-center gap-3 border-b border-[#e3e9e6] bg-white/90 px-4 py-3 backdrop-blur sm:px-6">
        <div className="flex min-w-0 items-center gap-3 mr-2">
          <div className="grid h-9 w-9 shrink-0 place-items-center rounded-full bg-[#e9f5f0] text-sm font-bold text-[#256b55]">{(user.name || user.email || "U").slice(0,1).toUpperCase()}</div>
          <div className="hidden min-w-0 lg:block"><p className="truncate text-sm font-semibold text-[#24322d]">{user.name || "Signed in"}</p><p className="truncate text-xs text-[#7b8782]">{user.email}</p></div>
        </div>
        <label className="flex items-center gap-2 text-xs font-medium text-[#64716c]">
          <span className="hidden sm:inline">Team</span>
          <select
            aria-label="Team"
            className="field min-w-[150px] py-2 text-sm font-medium"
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
          <label className="flex items-center gap-2 text-xs font-medium text-[#64716c]">
            <span className="hidden sm:inline">Application</span>
            <select
              aria-label="Application"
              className="field min-w-[170px] py-2 text-sm font-medium"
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
        {team && <span className="hidden items-center gap-1 rounded-full bg-[#eef3f1] px-2.5 py-1 text-xs font-semibold capitalize text-[#52615b] md:inline-flex"><UsersRound size={12} />{team.role}</span>}
        <button onClick={logout} title="Sign out" className="secondary-action ml-auto flex items-center gap-2 px-3 py-2 text-sm">
          <LogOut size={15} /><span className="hidden sm:inline">Sign out</span>
        </button>
      </div>
      {error && (
        <p role="alert" className="border-b border-red-100 bg-red-50 px-6 py-3 text-sm text-red-700">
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
          <div className="flex-1 flex flex-col min-w-0 min-h-[calc(100vh-72px)]">
            {pathname.startsWith("/platform") && user.platform_admin ? (
              children
            ) : !team ? (
              <main className="m-6 surface max-w-2xl p-8 space-y-3">
                <div className="grid h-12 w-12 place-items-center rounded-2xl bg-[#e9f5f0] text-[#256b55]"><UsersRound size={22} /></div>
                <h1 className="pt-3 text-2xl font-semibold tracking-tight">No team access yet</h1>
                <p className="text-sm leading-6 text-[#64716c]">
                  Your identity is registered. Ask a team owner to add you using
                  your verified email.
                </p>
                <p className="text-sm font-medium">
                  {user.email || "No email supplied by your identity provider."}
                </p>
                {!user.email_verified && (
                  <p className="text-sm text-amber-700">
                    Verify your email with your identity provider before a team
                    owner can find your account.
                  </p>
                )}
                {user.platform_admin && (
                  <Link className="inline-flex pt-3 text-sm font-semibold text-[#256b55] hover:underline" href="/platform">
                    Manage platform teams
                  </Link>
                )}
              </main>
            ) : !appsReady ? (
              <p className="p-10 text-sm text-[#64716c]">Loading applications…</p>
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
