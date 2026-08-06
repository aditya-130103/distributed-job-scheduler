"use client";

import { useEffect, useState, useCallback } from "react";
import { PlusCircle } from "lucide-react";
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
  const [jobs, setJobs] = useState<Job[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [filter, setFilter] = useState<JobStatus | "all">("all");
  const [pageSize, setPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [page, setPage] = useState(1);

  const fetchJobs = useCallback(async () => {
    try {
      const data = await listJobs();
      setJobs(data);
      setError(null);
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to fetch jobs");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    fetchJobs();
    const id = setInterval(fetchJobs, 5000);
    return () => clearInterval(id);
  }, [fetchJobs]);

  useEffect(() => { setPage(1); }, [filter, pageSize]);

  const filtered = filter === "all" ? jobs : jobs.filter((j) => j.status === filter);
  const sorted = [...filtered].sort(
    (a, b) => new Date(b.created_at).getTime() - new Date(a.created_at).getTime(),
  );
  const totalPages = Math.max(1, Math.ceil(sorted.length / pageSize));
  const safePage = Math.min(page, totalPages);
  const paginated = sorted.slice((safePage - 1) * pageSize, safePage * pageSize);

  return (
    <div className="flex flex-col flex-1 min-h-0">
      <Navbar title="All Jobs" subtitle={`${jobs.length} total · auto-refresh every 5s`} />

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
                onClick={() => setFilter(value)}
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

          <Link
            href="/jobs/new"
            className="ml-auto flex items-center gap-1.5 px-4 py-2 bg-[#6366F1] text-white text-sm font-medium rounded-xl hover:bg-indigo-700 transition-colors"
          >
            <PlusCircle size={15} />
            New Job
          </Link>
        </div>

        {/* Table card */}
        <div className="bg-white rounded-2xl border border-[#E5E7EB] mb-4">
          {loading ? (
            <div className="py-16 flex items-center justify-center text-[#6B7280] text-sm">
              Loading…
            </div>
          ) : (
            <JobTable jobs={paginated} />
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
                  onClick={() => setPageSize(size)}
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
              {sorted.length === 0
                ? "No jobs"
                : `${(safePage - 1) * pageSize + 1}–${Math.min(safePage * pageSize, sorted.length)} of ${sorted.length}`}
            </span>
            <div className="flex gap-1">
              <button
                onClick={() => setPage((p) => Math.max(1, p - 1))}
                disabled={safePage === 1}
                className="px-2.5 py-1 rounded-lg border border-[#E5E7EB] bg-white hover:bg-gray-50 disabled:opacity-40 disabled:cursor-not-allowed transition-colors"
              >
                ‹
              </button>
              <button
                onClick={() => setPage((p) => Math.min(totalPages, p + 1))}
                disabled={safePage === totalPages}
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
