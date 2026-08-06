import { Job, CreateJobRequest } from "./types";

const API_BASE =
  process.env.API_URL ??
  "http://localhost:3001";

async function apiFetch<T>(path: string, options?: RequestInit): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, {
    ...options,
    headers: { "Content-Type": "application/json", ...options?.headers },
  });
  if (!res.ok) {
    const body = await res.json().catch(() => ({}));
    throw new Error(body.error ?? `HTTP ${res.status}`);
  }
  return res.json() as Promise<T>;
}

export async function listJobs(): Promise<Job[]> {
  const jobs = await apiFetch<Job[]>("/jobs");
  return jobs ?? [];
}

export async function getJob(id: string): Promise<Job> {
  return apiFetch<Job>(`/jobs/${id}`);
}

export async function createJob(req: CreateJobRequest): Promise<Job> {
  return apiFetch<Job>("/jobs", {
    method: "POST",
    body: JSON.stringify(req),
  });
}

export async function cancelJob(id: string): Promise<void> {
  await apiFetch(`/jobs/${id}/cancel`, { method: "POST" });
}
