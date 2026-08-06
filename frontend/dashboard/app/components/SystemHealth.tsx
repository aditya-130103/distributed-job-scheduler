"use client";

import { Job } from "../lib/types";

interface MetricProps {
  label: string;
  value: string | number;
  sub?: string;
  accent?: string;
}

function Metric({ label, value, sub, accent = "text-[#111827]" }: MetricProps) {
  return (
    <div className="flex flex-col gap-0.5">
      <p className="text-xs text-[#6B7280]">{label}</p>
      <p className={`text-xl font-bold ${accent}`}>{value}</p>
      {sub && <p className="text-xs text-[#9CA3AF]">{sub}</p>}
    </div>
  );
}

export default function SystemHealth({ jobs }: { jobs: Job[] }) {
  const total = jobs.length;
  const completed = jobs.filter((j) => j.status === "completed").length;
  const failed = jobs.filter((j) => j.status === "failed").length;
  const pending = jobs.filter((j) => j.status === "pending").length;

  const successRate = total > 0 ? Math.round((completed / total) * 100) : 0;

  const finishedJobs = jobs.filter(
    (j) => j.status === "completed" || j.status === "failed",
  );
  const avgRuntime =
    finishedJobs.length > 0
      ? Math.round(
          finishedJobs.reduce(
            (sum, j) =>
              sum + (new Date(j.updated_at).getTime() - new Date(j.created_at).getTime()) / 1000,
            0,
          ) / finishedJobs.length,
        )
      : 0;

  return (
    <div className="grid grid-cols-2 gap-4">
      <Metric
        label="Success Rate"
        value={`${successRate}%`}
        sub={`${completed} of ${total} jobs`}
        accent={successRate >= 80 ? "text-[#10B981]" : successRate >= 50 ? "text-[#F59E0B]" : "text-[#EF4444]"}
      />
      <Metric
        label="Failed Jobs"
        value={failed}
        sub={total > 0 ? `${Math.round((failed / total) * 100)}% failure rate` : "—"}
        accent={failed > 0 ? "text-[#EF4444]" : "text-[#111827]"}
      />
      <Metric
        label="Avg Runtime"
        value={avgRuntime > 0 ? `${avgRuntime}s` : "—"}
        sub="across finished jobs"
      />
      <Metric
        label="Queue Length"
        value={pending}
        sub="pending jobs"
        accent={pending > 20 ? "text-[#F59E0B]" : "text-[#111827]"}
      />
    </div>
  );
}
