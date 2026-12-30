"use client";

import { use, useEffect, useState, useCallback, useTransition, useRef } from "react";
import { useRouter } from "next/navigation";
import { ArrowLeft, XCircle, Clock, RefreshCw, CheckCircle2, CircleX } from "lucide-react";
import { useAccess } from "../../components/AccessProvider";
import { getJob, getJobAttempts, cancelJob } from "../../lib/api";
import { Job, JobAttempts } from "../../lib/types";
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
  const [history, setHistory] = useState<JobAttempts>({ attempts: [], has_more: false });
  const [historyError, setHistoryError] = useState<string | null>(null);
  const [isPending, startTransition] = useTransition();

  const fetchJob = useCallback(async (signal?: AbortSignal) => {
    try {
      const [result, attempts] = await Promise.allSettled([
        getJob(id, scope, signal), getJobAttempts(id, scope, signal),
      ]);
      if (signal?.aborted || !alive.current) return;
      if (result.status === "rejected") throw result.reason;
      setJob(result.value);
      if (attempts.status === "fulfilled") {
        setHistory(attempts.value);
        setHistoryError(null);
      } else {
        setHistory({ attempts: [], has_more: false });
        setHistoryError("Execution history could not be loaded. Retrying shortly.");
      }
      setError(null);
    } catch (e) {
      if (signal?.aborted || !alive.current) return;
      setJob(null);
      setError(e instanceof Error ? e.message : "Failed to fetch job");
    } finally {
      if (!signal?.aborted && alive.current) setLoading(false);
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
            {job.next_attempt_at && <DetailRow label={job.deferred_reason ? "Next check (earliest)" : "Next retry (earliest)"} value={fmt(job.next_attempt_at)} />}
            <DetailRow label="Timeout"      value={`${job.timeout_seconds}s`} />
            <DetailRow label="Turnaround (including queue time)" value={job.status === "completed" || job.status === "failed" ? `${duration}s` : "—"} />
            {job.callback_url && (
              <DetailRow label="Callback URL" value={job.callback_url} />
            )}
            <DetailRow label="Created"      value={fmt(job.created_at)} />
            <DetailRow label="Last Updated" value={fmt(job.updated_at)} />
          </div>

          {job.deferred_reason && (
            <div className="rounded-2xl border border-amber-200 bg-amber-50 p-5 text-sm text-amber-900">
              <h2 className="font-semibold">Waiting for destination recovery</h2>
              <p className="mt-2">{job.deferred_reason === "circuit_half_open" ? "Another job is checking whether this service has recovered." : "Requests to this service are temporarily paused after repeated failures."} This wait does not use a retry.</p>
              {job.circuit_wait_started_at && <p className="mt-2 text-xs">Waiting since {fmt(job.circuit_wait_started_at)}. The maximum circuit wait is one hour.</p>}
            </div>
          )}

          {/* Keep the reason visible while a retry waits or runs. */}
          {job.status !== "completed" && job.error_message && (
            <div className="bg-white rounded-2xl border border-red-100 p-5">
              <h2 className="text-xs font-semibold text-[#EF4444] uppercase tracking-wide mb-3">Last failure</h2>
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

          {/* Durable execution history */}
          <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
            <h2 className="text-xs font-semibold text-[#6B7280] uppercase tracking-wide mb-4">Execution attempts</h2>
            {historyError ? <p role="alert" className="text-sm text-red-700">{historyError}</p> : history.attempts.length === 0 ? (
              <p className="text-sm text-[#6B7280]">No execution attempts recorded. Jobs that ran before history was enabled may have no records.</p>
            ) : (
              <ol className="space-y-4">
                {history.attempts.map((attempt) => (
                  <li key={attempt.attempt} className="rounded-xl border border-[#E5E7EB] p-4 text-sm space-y-2">
                    <p className="font-medium">Attempt {attempt.attempt + 1} · {{ running: "Running", completed: "Completed", retry: "Retry scheduled", failed: "Failed" }[attempt.status]}</p>
                    <p className="text-xs text-[#6B7280]">Started: {attempt.started_at ? fmt(attempt.started_at) : "Not recorded"} · Finished: {attempt.finished_at ? fmt(attempt.finished_at) : "In progress"}</p>
                    {attempt.error && <p className="break-words text-red-700">{attempt.error}{attempt.http_status ? ` · HTTP ${attempt.http_status}` : ""}</p>}
                    {attempt.error && <p className="text-xs text-[#6B7280]">{attempt.retryable ? "Temporary failure" : "Permanent failure"}{attempt.status === "failed" && attempt.retryable ? " · retry budget exhausted" : ""}</p>}
                    {attempt.next_attempt_at && <p className="text-xs text-[#6B7280]">Retry scheduled for {fmt(attempt.next_attempt_at)}</p>}
                  </li>
                ))}
              </ol>
            )}
            {history.has_more && <p className="mt-3 text-xs text-[#6B7280]">Showing the latest 50 attempts. Older attempts remain stored.</p>}
          </div>
        </div>
      </main>
    </div>
  );
}
