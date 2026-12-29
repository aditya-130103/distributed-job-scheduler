"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { Job } from "../lib/types";
import { Loader2 } from "lucide-react";

export default function RunningJobs({ jobs, pendingCount }: { jobs: Job[]; pendingCount: number }) {
  const [now, setNow] = useState(0);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  const running = jobs.filter((j) => j.status === "running");

  if (running.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center py-10 gap-2.5">
        <div className="w-10 h-10 rounded-xl bg-green-50 flex items-center justify-center text-lg">
          🎉
        </div>
        <p className="text-sm font-medium text-[#111827]">No running jobs</p>
        <p className="text-xs text-[#6B7280]">{pendingCount} jobs waiting</p>
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-3">
      {running.slice(0, 5).map((job) => {
        const elapsed = Math.max(0, Math.round(
          (now - new Date(job.updated_at).getTime()) / 1000,
        ));
        return (
          <Link
            key={job.id}
            href={`/jobs/${job.id}?team_id=${job.team_id}`}
            className="flex items-center gap-3 p-3 rounded-xl border border-[#E5E7EB] hover:border-indigo-200 hover:bg-indigo-50/30 transition-all group"
          >
            <div className="w-8 h-8 rounded-lg bg-[#DBEAFE] flex items-center justify-center shrink-0">
              <Loader2 size={14} className="text-[#1D4ED8] animate-spin" />
            </div>
            <div className="flex-1 min-w-0">
              <p className="text-xs font-medium text-[#111827] truncate font-mono">
                {job.id.slice(0, 12)}…
              </p>
              <p className="text-xs text-[#6B7280] mt-0.5">{job.type} · {elapsed}s this attempt</p>
            </div>
            <div className="w-1.5 h-1.5 rounded-full bg-[#6366F1] animate-pulse shrink-0" />
          </Link>
        );
      })}
      {running.length > 5 && (
        <p className="text-xs text-[#6B7280] text-center pt-1">
          +{running.length - 5} more running
        </p>
      )}
    </div>
  );
}
