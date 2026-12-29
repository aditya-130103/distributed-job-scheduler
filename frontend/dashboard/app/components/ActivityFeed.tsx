"use client";

import { Job } from "../lib/types";
import Link from "next/link";
import { CheckCircle2, CircleX, RefreshCcw, Play, Clock } from "lucide-react";

interface ActivityEvent {
  job: Job;
  event: "completed" | "failed" | "running" | "pending" | "cancelled";
  time: string;
}

const EVENT_CONFIG = {
  completed: { icon: CheckCircle2, color: "text-[#10B981]", bg: "bg-[#D1FAE5]", label: "completed" },
  failed:    { icon: CircleX,      color: "text-[#EF4444]", bg: "bg-[#FEE2E2]", label: "failed" },
  running:   { icon: Play,         color: "text-[#6366F1]", bg: "bg-indigo-50", label: "started" },
  pending:   { icon: Clock,        color: "text-[#F59E0B]", bg: "bg-[#FEF3C7]", label: "queued" },
  cancelled: { icon: RefreshCcw,   color: "text-[#6B7280]", bg: "bg-[#E5E7EB]", label: "cancelled" },
};

function timeAgo(iso: string) {
  const diff = Math.round((Date.now() - new Date(iso).getTime()) / 1000);
  if (diff < 60) return `${diff}s ago`;
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  return `${Math.floor(diff / 3600)}h ago`;
}

export default function ActivityFeed({ jobs }: { jobs: Job[] }) {
  // Create an event per job for its current status, sorted by updated_at desc
  const events: ActivityEvent[] = [...jobs]
    .sort((a, b) => new Date(b.updated_at).getTime() - new Date(a.updated_at).getTime())
    .slice(0, 8)
    .map((job) => ({ job, event: job.status, time: job.updated_at }));

  if (events.length === 0) {
    return (
      <div className="py-8 text-center text-sm text-[#6B7280]">No recent activity</div>
    );
  }

  return (
    <div className="flex flex-col gap-0">
      {events.map(({ job, event, time }, i) => {
        const cfg = EVENT_CONFIG[event];
        const Icon = cfg.icon;
        return (
          <div key={job.id + i} className="flex items-start gap-3 py-2.5 border-b border-[#F3F4F6] last:border-0">
            <div className={`w-7 h-7 rounded-lg ${cfg.bg} flex items-center justify-center shrink-0 mt-0.5`}>
              <Icon size={13} className={cfg.color} />
            </div>
            <div className="flex-1 min-w-0">
              <p className="text-sm text-[#111827]">
                <span className="font-medium">Job </span>
                <Link
                  href={`/jobs/${job.id}?team_id=${job.team_id}`}
                  className="font-mono text-xs text-[#6366F1] hover:underline"
                >
                  #{job.id.slice(0, 8)}
                </Link>
                <span className="text-[#6B7280]"> {cfg.label}</span>
              </p>
              <p className="text-xs text-[#9CA3AF] mt-0.5">{timeAgo(time)}</p>
            </div>
          </div>
        );
      })}
    </div>
  );
}
