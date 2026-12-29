"use client";

import { use, useEffect, useState, useCallback, useTransition, useRef } from "react";
import { useRouter } from "next/navigation";
import { ArrowLeft, XCircle, Clock, RefreshCw, CheckCircle2, CircleX } from "lucide-react";
import { useAccess } from "../../components/AccessProvider";
import { getJob, cancelJob } from "../../lib/api";
import { Job } from "../../lib/types";
import Navbar from "../../components/Navbar";
import StatusBadge from "../../components/StatusBadge";

function fmt(iso: string) {
  return new Date(iso).toLocaleString(undefined, {
    year: "numeric", month: "short", day: "numeric",
    hour: "2-digit", minute: "2-digit", second: "2-digit",
  });
}

function DetailRow({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="flex gap-4 py-3 border-b border-[#F3F4F6] last:border-0">
      <span className="text-xs text-[#6B7280] w-36 shrink-0 pt-0.5 font-medium">{label}</span>
      <span className="text-sm text-[#111827] break-all">{value}</span>
    </div>
  );
}


const STATUS_ICON = {
  completed: <CheckCircle2 size={16} className="text-[#10B981]" />,
  failed:    <CircleX size={16} className="text-[#EF4444]" />,
  running:   <RefreshCw size={16} className="text-[#6366F1] animate-spin" />,
  pending:   <Clock size={16} className="text-[#F59E0B]" />,
  cancelled: <XCircle size={16} className="text-[#6B7280]" />,
};

export default function JobDetailPage({ params }: { params: Promise<{ id: string }> }) {
  const { id } = use(params);
  const router = useRouter();
  const {scope,canWrite} = useAccess();
  const alive = useRef(true);
  useEffect(()=>{alive.current=true;return ()=>{alive.current=false;};},[]);
  const [job, setJob] = useState<Job | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [cancelError, setCancelError] = useState<string | null>(null);
  const [isPending, startTransition] = useTransition();

  const fetchJob = useCallback(async (signal?: AbortSignal) => {
    try {
      const data = await getJob(id, scope, signal);
      if (signal?.aborted || !alive.current) return;
      setJob(data);
      setError(null);
    } catch (e) {
      if (signal?.aborted || !alive.current) return;
      setJob(null);
      setError(e instanceof Error ? e.message : "Failed to fetch job");
    } finally {
      setLoading(false);
    }
  }, [id,scope]);

  useEffect(() => {
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    async function refresh() {await fetchJob(controller.signal);if (!controller.signal.aborted) timer=setTimeout(refresh,5000);}
    void refresh();
    return ()=>{controller.abort();clearTimeout(timer);};
  }, [fetchJob]);

  function handleCancel() {
    setCancelError(null);
    startTransition(async () => {
      try {
        await cancelJob(id, scope);
        if (!alive.current) return;
        await fetchJob();
      } catch (e) {
        setCancelError(e instanceof Error ? e.message : "Failed to cancel");
      }
    });
  }

  if (loading) {
    return (
      <div className="flex flex-col flex-1">
        <Navbar title="Job Detail" />
        <main className="flex-1 p-6 flex items-center justify-center text-[#6B7280] text-sm">
          Loading…
        </main>
      </div>
    );
  }

  if (error || !job) {
    return (
      <div className="flex flex-col flex-1">
        <Navbar title="Job Detail" />
        <main className="flex-1 p-6">
          <div className="bg-red-50 border border-red-200 text-red-700 text-sm px-4 py-3 rounded-xl">
            {error ?? "Job not found"}
          </div>
        </main>
      </div>
    );
  }

  const canCancel = canWrite && job.status === "pending";
  const duration = Math.round(
    (new Date(job.updated_at).getTime() - new Date(job.created_at).getTime()) / 1000,
  );

  return (
    <div className="flex flex-col flex-1 min-h-0">
      <Navbar title="Job Detail" subtitle={`ID: ${job.id}`} />

      <main className="flex-1 p-6 overflow-y-auto">
        <div className="max-w-3xl space-y-4">
          {/* Header card */}
          <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
            <button
              onClick={() => router.back()}
              className="flex items-center gap-1.5 text-xs text-[#6B7280] hover:text-[#111827] transition-colors mb-4"
            >
              <ArrowLeft size={13} /> Back
            </button>

            <div className="flex items-start justify-between gap-4">
              <div className="space-y-3">
                <div className="flex items-center gap-2.5">
                  {STATUS_ICON[job.status]}
                  <StatusBadge status={job.status} />
                  <span className="inline-flex items-center px-2 py-0.5 rounded-md text-xs font-medium bg-gray-100 text-[#374151]">
                    {job.type}
                  </span>
                </div>
                <p className="font-mono text-xs text-[#9CA3AF] select-all">{job.id}</p>
              </div>

              {canCancel && (
                <button
                  onClick={handleCancel}
                  disabled={isPending}
                  className="flex items-center gap-1.5 px-4 py-2 text-sm font-medium text-[#EF4444] border border-red-200 rounded-xl hover:bg-red-50 transition-colors disabled:opacity-50 shrink-0"
                >
                  <XCircle size={15} />
                  {isPending ? "Cancelling…" : "Cancel Job"}
                </button>
              )}
            </div>

            {cancelError && (
              <p className="mt-3 text-xs text-[#EF4444]">{cancelError}</p>
            )}
          </div>

          {/* Details */}
          <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
            <h2 className="text-xs font-semibold text-[#6B7280] uppercase tracking-wide mb-1">Details</h2>
            <DetailRow label="Status"       value={<StatusBadge status={job.status} />} />
            <DetailRow label="Application" value={job.application_name} />
            <DetailRow label="Type"         value={job.type} />
            <DetailRow label="Retries"      value={`${job.retry_count} / ${job.max_retries}`} />
            <DetailRow label="Timeout"      value={`${job.timeout_seconds}s`} />
            <DetailRow label="Turnaround (including queue time)" value={job.status === "completed" || job.status === "failed" ? `${duration}s` : "—"} />
            {job.callback_url && (
              <DetailRow label="Callback URL" value={job.callback_url} />
            )}
            <DetailRow label="Created"      value={fmt(job.created_at)} />
            <DetailRow label="Last Updated" value={fmt(job.updated_at)} />
          </div>

          {/* Error — failed jobs only */}
          {job.status === "failed" && job.error_message && (
            <div className="bg-white rounded-2xl border border-red-100 p-5">
              <h2 className="text-xs font-semibold text-[#EF4444] uppercase tracking-wide mb-3">Error</h2>
              <pre className="text-xs font-mono bg-red-50 rounded-xl px-4 py-3 overflow-auto text-red-700 max-h-48 whitespace-pre-wrap break-all">
                {job.error_message}
              </pre>
            </div>
          )}

          {/* Payload */}
          <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
            <h2 className="text-xs font-semibold text-[#6B7280] uppercase tracking-wide mb-3">Payload</h2>
            <pre className="text-xs font-mono bg-[#F8FAFC] rounded-xl px-4 py-3 overflow-auto text-[#374151] max-h-64 border border-[#E5E7EB]">
              {JSON.stringify(job.payload, null, 2)}
            </pre>
          </div>

          {/* Timeline */}
          <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
            <h2 className="text-xs font-semibold text-[#6B7280] uppercase tracking-wide mb-4">Timeline</h2>
            <ol className="space-y-4">
              {[
                { label: "Submitted", time: job.created_at, always: true },
                { label: job.status === "running" ? "Running" : "Processed", time: job.updated_at, always: false },
              ].map(({ label, time, always }, i) => {
                if (!always && job.status === "pending") return null;
                return (
                  <li key={i} className="flex items-start gap-3">
                    <div className="mt-0.5 w-2.5 h-2.5 rounded-full bg-[#6366F1] shrink-0 ring-4 ring-indigo-50" />
                    <div>
                      <p className="text-sm font-medium text-[#111827]">{label}</p>
                      <p className="text-xs text-[#6B7280] mt-0.5">{fmt(time)}</p>
                    </div>
                  </li>
                );
              })}
            </ol>
          </div>
        </div>
      </main>
    </div>
  );
}
