export type JobStatus = "pending" | "running" | "completed" | "failed" | "cancelled";
export type JobType = "noop" | "http_call" | "shell";

export interface Job {
  id: string;
  team_id: string;
  application_id: string;
  application_name: string;
  type: JobType;
  status: JobStatus;
  payload: Record<string, unknown>;
  max_retries: number;
  retry_count: number;
  timeout_seconds: number;
  callback_url: string;
  error_message: string | null;
  deferred_reason: string | null;
  circuit_wait_started_at: string | null;
  next_attempt_at: string | null;
  created_at: string;
  updated_at: string;
}

export interface JobAttempt {
  attempt: number;
  worker_id: string;
  status: "running" | "completed" | "retry" | "failed";
  started_at: string | null;
  finished_at: string | null;
  error: string | null;
  http_status: number | null;
  retryable: boolean | null;
  next_attempt_at: string | null;
}
export interface JobAttempts {
  attempts: JobAttempt[];
  has_more: boolean;
}

export interface CreateJobRequest {
  application_id: string;
  type: JobType;
  payload?: Record<string, unknown>;
  max_retries?: number;
  timeout_seconds?: number;
  callback_url?: string;
}

export interface DashboardStats {
  total: number;
  pending: number;
  running: number;
  completed: number;
  failed: number;
  cancelled: number;
}
