import { Job, JobAttempts, CreateJobRequest, DashboardStats } from "./types";
export interface Scope {
  teamID: string;
  applicationID: string;
  csrf: string;
}
export interface JobPage {
  jobs: Job[];
  next_cursor: string;
}
export async function apiFetch<T>(
  path: string,
  options?: RequestInit,
): Promise<T> {
  const res = await fetch(`/api${path}`, {
    ...options,
    credentials: "same-origin",
    cache: "no-store",
    headers: { "Content-Type": "application/json", ...options?.headers },
  });
  if (!res.ok) {
    if (res.status === 401)
      window.dispatchEvent(new Event("scheduler-session-expired"));
    if (
      (res.status === 403 || res.status === 404) &&
      (path.startsWith("/jobs") || path.startsWith("/teams/"))
    )
      window.dispatchEvent(new Event("scheduler-access-changed"));
    const body = await res.json().catch(() => ({}));
    throw new Error(body.error ?? `HTTP ${res.status}`);
  }
  if (res.status === 204) return undefined as T;
  return res.json() as Promise<T>;
}
function scoped(
  path: string,
  scope: Scope,
  extra: Record<string, string> = {},
) {
  return `${path}?${new URLSearchParams({ team_id: scope.teamID, ...(scope.applicationID ? { application_id: scope.applicationID } : {}), ...extra })}`;
}
export function listJobs(
  scope: Scope,
  filters: Record<string, string> = {},
  signal?: AbortSignal,
) {
  return apiFetch<JobPage>(scoped("/jobs", scope, filters), { signal });
}
export function jobSummary(scope: Scope, signal?: AbortSignal) {
  return apiFetch<DashboardStats>(scoped("/jobs/summary", scope), { signal });
}
export function getJob(id: string, scope: Scope, signal?: AbortSignal) {
  return apiFetch<Job>(scoped(`/jobs/${id}`, scope), { signal });
}
export function getJobAttempts(id: string, scope: Scope, signal?: AbortSignal) {
  return apiFetch<JobAttempts>(scoped(`/jobs/${id}/attempts`, scope), { signal });
}
export function createJob(
  req: CreateJobRequest,
  scope: Scope,
  idempotencyKey: string,
) {
  return apiFetch<Job>(scoped("/jobs", scope), {
    method: "POST",
    headers: { "X-CSRF-Token": scope.csrf, "Idempotency-Key": idempotencyKey },
    body: JSON.stringify(req),
  });
}
export async function cancelJob(id: string, scope: Scope) {
  await apiFetch(scoped(`/jobs/${id}/cancel`, scope), {
    method: "POST",
    headers: { "X-CSRF-Token": scope.csrf },
  });
}
