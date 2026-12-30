"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import {
  Briefcase,
  CheckCircle2,
  CircleX,
  Loader2,
} from "lucide-react";
import { listJobs, jobSummary } from "./lib/api";
import { useAccess } from "./components/AccessProvider";
import { Job, DashboardStats } from "./lib/types";
import Navbar from "./components/Navbar";
import DashboardCard from "./components/DashboardCard";
import JobTable from "./components/JobTable";
import QueueOverview from "./components/QueueOverview";
import RunningJobs from "./components/RunningJobs";
import ActivityFeed from "./components/ActivityFeed";
import SystemHealth from "./components/SystemHealth";

function timeAgo(d: Date) {
  const diff = Math.round((Date.now() - d.getTime()) / 1000);
  if (diff < 5) return "just now";
  if (diff < 60) return `${diff}s ago`;
  return `${Math.floor(diff / 60)}m ago`;
}

export default function DashboardPage() {
  const { scope } = useAccess();
  const [stats, setStats] = useState<DashboardStats>({total:0,pending:0,running:0,completed:0,failed:0,cancelled:0});
  const [running, setRunning] = useState<Job[]>([]);
  const [jobs, setJobs] = useState<Job[]>([]);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [lastUpdated, setLastUpdated] = useState<Date | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    async function refresh() {
      setRefreshing(true);
      try {
        const [page, summary, active] = await Promise.all([
          listJobs(scope, {limit:"50"}, controller.signal), jobSummary(scope, controller.signal),
          listJobs(scope, {status:"running",limit:"50"}, controller.signal),
        ]);
        if (controller.signal.aborted) return;
        setJobs(page.jobs); setStats(summary); setRunning(active.jobs); setLastUpdated(new Date()); setError(null);
      } catch (e) { if (!controller.signal.aborted) {setJobs([]);setRunning([]);setStats({total:0,pending:0,running:0,completed:0,failed:0,cancelled:0});setError(e instanceof Error ? e.message : "Failed to fetch jobs");} }
      finally { if (!controller.signal.aborted) {setLoading(false);setRefreshing(false);timer=setTimeout(refresh,5000);} }
    }
    void refresh();
    return () => {controller.abort();clearTimeout(timer);};
  }, [scope]);

  const recent = [...jobs]
    .sort((a, b) => new Date(b.created_at).getTime() - new Date(a.created_at).getTime())
    .slice(0, 6);

  const unavailable = loading || error !== null;
  const subtitle = error ? "Refresh failed · retrying every 5s" : lastUpdated
    ? `Updated ${timeAgo(lastUpdated)} · auto-refresh every 5s`
    : "Loading…";

  return (
    <div className="flex flex-col flex-1 min-h-0">
      <Navbar title="Dashboard" subtitle={subtitle} refreshing={refreshing} />

      <main className="flex-1 p-6 overflow-y-auto">
        {error && (
          <div className="mb-5 bg-red-50 border border-red-200 text-red-700 text-sm px-4 py-3 rounded-xl">
            {error}
          </div>
        )}

        {/* Stats row */}
        <div className="grid grid-cols-2 xl:grid-cols-4 gap-4 mb-6">
          <DashboardCard
            title="Total Jobs"
            value={unavailable ? "—" : stats.total}
            icon={<Briefcase size={18} className="text-[#6366F1]" />}
            iconBg="bg-indigo-50"
            description="stored jobs in selected scope"
          />
          <DashboardCard
            title="Running"
            value={unavailable ? "—" : stats.running}
            icon={<Loader2 size={18} className={`text-blue-600 ${stats.running > 0 ? "animate-spin" : ""}`} />}
            iconBg="bg-blue-50"
            description="currently executing"
          />
          <DashboardCard
            title="Completed"
            value={unavailable ? "—" : stats.completed}
            icon={<CheckCircle2 size={18} className="text-[#10B981]" />}
            iconBg="bg-emerald-50"
            description="successfully finished"
          />
          <DashboardCard
            title="Failed"
            value={unavailable ? "—" : stats.failed}
            icon={<CircleX size={18} className="text-[#EF4444]" />}
            iconBg="bg-red-50"
            description="need attention"
          />
        </div>

        {/* Middle row: Queue overview + Running jobs */}
        <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 mb-4">
          <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
            <h2 className="text-[15px] font-semibold text-[#111827] mb-4">Job Status Overview</h2>
            {error ? <Unavailable /> : loading ? <Skeleton /> : <QueueOverview counts={stats} />}
          </div>

          <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
            <div className="flex items-center justify-between mb-4">
              <h2 className="text-[15px] font-semibold text-[#111827]">Running Jobs</h2>
              {stats.running > 0 && (
                <span className="text-xs font-medium text-[#6366F1] bg-indigo-50 px-2 py-0.5 rounded-full">
                  {stats.running} active
                </span>
              )}
            </div>
            {error ? <Unavailable /> : loading ? <Skeleton /> : <RunningJobs jobs={running} pendingCount={stats.pending} totalRunning={stats.running} />}
          </div>
        </div>

        {/* Bottom row: Recent jobs + Activity + Health */}
        <div className="grid grid-cols-1 xl:grid-cols-3 gap-4">
          {/* Recent jobs — takes 2 cols */}
          <div className="xl:col-span-2 bg-white rounded-2xl border border-[#E5E7EB]">
            <div className="px-5 py-4 border-b border-[#F3F4F6] flex items-center justify-between">
              <h2 className="text-[15px] font-semibold text-[#111827]">Recent Jobs</h2>
              <Link
                href={`/jobs?team_id=${scope.teamID}`}
                className="text-xs font-medium text-[#6366F1] hover:underline transition-colors"
              >
                View all →
              </Link>
            </div>
            {error ? <Unavailable /> : loading ? (
              <div className="py-12 flex justify-center text-[#6B7280] text-sm">Loading…</div>
            ) : (
              <JobTable jobs={recent} />
            )}
          </div>

          {/* Right column: Activity feed + System health */}
          <div className="flex flex-col gap-4">
            <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
              <h2 className="text-[15px] font-semibold text-[#111827] mb-3">Updates from Recent Jobs</h2>
              {error ? <Unavailable /> : loading ? <Skeleton /> : <ActivityFeed jobs={jobs} />}
            </div>

            <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
              <h2 className="text-[15px] font-semibold text-[#111827] mb-4">Recent Job Outcomes (up to 50)</h2>
              {error ? <Unavailable /> : loading ? <Skeleton /> : <SystemHealth jobs={jobs} />}
            </div>
          </div>
        </div>
      </main>
    </div>
  );
}

function Unavailable() {
  return <p className="py-8 text-center text-sm text-[#6B7280]">Job data unavailable. Retrying shortly.</p>;
}

function Skeleton() {
  return (
    <div className="animate-pulse space-y-3">
      {[1, 2, 3].map((i) => (
        <div key={i} className="h-4 bg-gray-100 rounded-lg" style={{ width: `${70 + i * 10}%` }} />
      ))}
    </div>
  );
}
