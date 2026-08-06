"use client";

import { Job, JobStatus } from "../lib/types";

const STATUS_COLORS: Record<JobStatus, string> = {
  pending:   "#F59E0B",
  running:   "#6366F1",
  completed: "#10B981",
  failed:    "#EF4444",
  cancelled: "#9CA3AF",
};

const STATUS_LABELS: Record<JobStatus, string> = {
  pending:   "Pending",
  running:   "Running",
  completed: "Completed",
  failed:    "Failed",
  cancelled: "Cancelled",
};

const ORDER: JobStatus[] = ["running", "pending", "completed", "failed", "cancelled"];

export default function QueueOverview({ jobs }: { jobs: Job[] }) {
  const total = jobs.length;

  const counts = jobs.reduce<Record<JobStatus, number>>(
    (acc, job) => { acc[job.status] = (acc[job.status] ?? 0) + 1; return acc; },
    { pending: 0, running: 0, completed: 0, failed: 0, cancelled: 0 },
  );

  if (total === 0) {
    return (
      <div className="h-40 flex items-center justify-center text-sm text-[#6B7280]">
        No jobs yet
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      {ORDER.filter((s) => counts[s] > 0).map((status) => {
        const count = counts[status];
        const pct = Math.round((count / total) * 100);
        return (
          <div key={status}>
            <div className="flex items-center justify-between mb-1.5">
              <div className="flex items-center gap-2">
                <span
                  className="w-2 h-2 rounded-full"
                  style={{ backgroundColor: STATUS_COLORS[status] }}
                />
                <span className="text-sm font-medium text-[#111827]">{STATUS_LABELS[status]}</span>
              </div>
              <div className="flex items-center gap-3">
                <span className="text-sm font-semibold text-[#111827]">{count}</span>
                <span className="text-xs text-[#6B7280] w-8 text-right">{pct}%</span>
              </div>
            </div>
            <div className="h-1.5 bg-[#F3F4F6] rounded-full overflow-hidden">
              <div
                className="h-full rounded-full transition-all duration-500"
                style={{ width: `${pct}%`, backgroundColor: STATUS_COLORS[status] }}
              />
            </div>
          </div>
        );
      })}
    </div>
  );
}
