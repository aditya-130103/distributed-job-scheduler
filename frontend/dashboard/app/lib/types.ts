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
  created_at: string;
  updated_at: string;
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
