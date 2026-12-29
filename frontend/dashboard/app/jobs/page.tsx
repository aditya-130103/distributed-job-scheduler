"use client";

import { useEffect, useState } from "react";
import { PlusCircle } from "lucide-react";
import { useAccess } from "../components/AccessProvider";
import { listJobs } from "../lib/api";
import { Job, JobStatus } from "../lib/types";
import Navbar from "../components/Navbar";
import JobTable from "../components/JobTable";
import Link from "next/link";

const STATUS_FILTERS: { label: string; value: JobStatus | "all" }[] = [
  { label: "All",       value: "all" },
  { label: "Pending",   value: "pending" },
  { label: "Running",   value: "running" },
  { label: "Completed", value: "completed" },
  { label: "Failed",    value: "failed" },
  { label: "Cancelled", value: "cancelled" },
];

const PAGE_SIZES = [10, 20, 50, 100];
const DEFAULT_PAGE_SIZE = 20;

export default function JobsPage() {
  const {scope, canWrite} = useAccess();
  const [cursors, setCursors] = useState<string[]>([""]);
  const [nextCursor, setNextCursor] = useState("");
  const [jobs, setJobs] = useState<Job[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [filter, setFilter] = useState<JobStatus | "all">("all");
  const [pageSize, setPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [page, setPage] = useState(1);

  const cursor = cursors[page - 1] ?? "";
  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    async function refresh() {
      try {
        const data = await listJobs(scope,{limit:String(pageSize),cursor,...(filter === "all" ? {} : {status:filter})},controller.signal);
        if (controller.signal.aborted) return;
        setJobs(data.jobs);setNextCursor(data.next_cursor);setError(null);
      } catch(e) {if (!controller.signal.aborted) {setJobs([]);setError(e instanceof Error ? e.message : "Failed to fetch jobs");}}
      finally {if (!controller.signal.aborted) {setLoading(false);timer=setTimeout(refresh,5000);}}
    }
    void refresh();
    return () => {controller.abort();clearTimeout(timer);};
  }, [scope,filter,pageSize,cursor]);
  function resetPage() {setPage(1);setCursors([""]);setNextCursor("");setJobs([]);setLoading(true);}

  return (
    <div className="flex flex-col flex-1 min-h-0">
      <Navbar title="All Jobs" subtitle={`Page ${page} · ${jobs.length} jobs · auto-refresh every 5s`} />

      <main className="flex-1 p-6 overflow-y-auto">
        {error && (
          <div className="mb-4 bg-red-50 border border-red-200 text-red-700 text-sm px-4 py-3 rounded-xl">
            {error}
          </div>
        )}

        {/* Toolbar */}
        <div className="flex items-center gap-2 flex-wrap mb-4">
          <div className="flex items-center gap-1.5 bg-white border border-[#E5E7EB] rounded-xl p-1">
            {STATUS_FILTERS.map(({ label, value }) => (
              <button
                key={value}
                onClick={() => {setFilter(value);resetPage();}}
                className={`px-3 py-1.5 rounded-lg text-xs font-medium transition-all duration-150 ${
                  filter === value
                    ? "bg-[#6366F1] text-white shadow-sm"
                    : "text-[#6B7280] hover:text-[#111827] hover:bg-gray-50"
                }`}
              >
                {label}
              </button>
            ))}
          </div>

          {canWrite && <Link
            href={`/jobs/new?team_id=${scope.teamID}`}
            className="ml-auto flex items-center gap-1.5 px-4 py-2 bg-[#6366F1] text-white text-sm font-medium rounded-xl hover:bg-indigo-700 transition-colors"
          >
            <PlusCircle size={15} />
            New Job
          </Link>}
        </div>

        {/* Table card */}
        <div className="bg-white rounded-2xl border border-[#E5E7EB] mb-4">
          {loading ? (
            <div className="py-16 flex items-center justify-center text-[#6B7280] text-sm">
              Loading…
            </div>
          ) : (
            <JobTable jobs={jobs} />
          )}
        </div>

        {/* Pagination */}
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-2 text-xs text-[#6B7280]">
            <span>Rows per page:</span>
            <div className="flex items-center gap-1">
              {PAGE_SIZES.map((size) => (
                <button
                  key={size}
                  onClick={() => {setPageSize(size);resetPage();}}
                  className={`px-2.5 py-1 rounded-lg font-medium transition-colors ${
                    pageSize === size
                      ? "bg-[#6366F1] text-white"
                      : "bg-white border border-[#E5E7EB] text-[#6B7280] hover:bg-gray-50"
                  }`}
                >
                  {size}
                </button>
              ))}
            </div>
          </div>

          <div className="flex items-center gap-3 text-xs text-[#6B7280]">
            <span>
              Page {page}
            </span>
            <div className="flex gap-1">
              <button
                onClick={() => {setLoading(true);setPage(p => Math.max(1,p-1));}}
                disabled={page === 1 || loading}
                className="px-2.5 py-1 rounded-lg border border-[#E5E7EB] bg-white hover:bg-gray-50 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
              >
                ‹
              </button>
              <button
                onClick={() => {setCursors(c => [...c.slice(0,page),nextCursor]);setLoading(true);setPage(p=>p+1);}}
                disabled={!nextCursor || loading}
                className="px-2.5 py-1 rounded-lg border border-[#E5E7EB] bg-white hover:bg-gray-50 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
              >
                ›
              </button>
            </div>
          </div>
        </div>
      </main>
    </div>
  );
}
