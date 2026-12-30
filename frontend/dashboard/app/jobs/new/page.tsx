"use client";

import { useState, useEffect, useRef } from "react";
import { useRouter } from "next/navigation";
import { Send } from "lucide-react";
import { useAccess } from "../../components/AccessProvider";
import { createJob } from "../../lib/api";
import { CreateJobRequest, JobType } from "../../lib/types";
import Navbar from "../../components/Navbar";

const JOB_TYPES: { value: JobType; label: string; description: string }[] = [
  { value: "noop", label: "No-op", description: "Dummy job, no execution" },
  {
    value: "http_call",
    label: "HTTP Call",
    description: "Send an HTTP request",
  },
  { value: "shell", label: "Shell", description: "Execute a shell command" },
];

const DEFAULT_PAYLOADS: Record<JobType, string> = {
  noop: "{}",
  http_call: JSON.stringify({ url: "https://tasks.example.com/" }, null, 2),
  shell: JSON.stringify({ command: "echo hello" }, null, 2),
};

export default function NewJobPage() {
  const router = useRouter();
  const { scope, canWrite, applications, user } = useAccess();
  const policy = user.execution_policy;
  const origins = policy?.allowed_origins ?? [];
  const [applicationID, setApplicationID] = useState(scope.applicationID);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  const [type, setType] = useState<JobType>("noop");
  const [payload, setPayload] = useState(DEFAULT_PAYLOADS.noop);
  const [maxRetries, setMaxRetries] = useState(3);
  const [timeoutSeconds, setTimeoutSeconds] = useState(30);
  const [callbackUrl, setCallbackUrl] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inFlight = useRef(false);
  const submission = useRef<{ request: string; key: string } | null>(null);

  function handleTypeChange(t: JobType) {
    setType(t);
    setPayload(
      t === "http_call" && origins.length
        ? JSON.stringify({ url: origins[0] + "/" }, null, 2)
        : DEFAULT_PAYLOADS[t],
    );
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (inFlight.current) return;
    inFlight.current = true;
    setSubmitting(true);
    setError(null);
    try {
      let parsedPayload: Record<string, unknown> = {};
      try {
        parsedPayload = JSON.parse(payload);
      } catch {
        setError("Payload must be valid JSON");
        setSubmitting(false);
        return;
      }
      const request: CreateJobRequest = {
        application_id: applicationID,
        type,
        payload: parsedPayload,
        max_retries: maxRetries,
        timeout_seconds: timeoutSeconds,
        callback_url: callbackUrl || undefined,
      };
      const serialized = JSON.stringify(request);
      if (submission.current?.request !== serialized) {
        submission.current = { request: serialized, key: crypto.randomUUID() };
      }
      const job = await createJob(request, scope, submission.current.key);
      if (!alive.current) return;
      router.push(`/jobs/${job.id}?team_id=${job.team_id}`);
    } catch (e) {
      setError(e instanceof Error ? e.message : "Failed to create job");
    } finally {
      inFlight.current = false;
      if (alive.current) setSubmitting(false);
    }
  }

  if (!canWrite)
    return (
      <main className="p-10">
        Your team role allows viewing jobs. An operator can submit jobs.
      </main>
    );

  return (
    <div className="flex flex-col flex-1 min-h-0">
      <Navbar title="Submit Job" subtitle="Configure and dispatch a new job" />

      <main className="flex-1 p-6 overflow-y-auto">
        <div className="max-w-2xl">
          {error && (
            <div className="mb-5 bg-red-50 border border-red-200 text-red-700 text-sm px-4 py-3 rounded-xl">
              {error}
            </div>
          )}

          <form onSubmit={handleSubmit} className="space-y-4">
            <label className="block">
              Application
              <select
                required
                aria-label="Job application"
                className="ml-3 rounded border p-2"
                value={applicationID}
                onChange={(e) => setApplicationID(e.target.value)}
              >
                <option value="">Choose an application</option>
                {applications
                  .filter(
                    (a) =>
                      a.enabled &&
                      (!scope.applicationID || a.id === scope.applicationID),
                  )
                  .map((a) => (
                    <option key={a.id} value={a.id}>
                      {a.name}
                    </option>
                  ))}
              </select>
            </label>
            {/* Job type selector */}
            <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
              <label className="text-xs font-semibold text-[#6B7280] uppercase tracking-wide block mb-3">
                Job Type
              </label>
              <div className="grid grid-cols-3 gap-3">
                {JOB_TYPES.filter(
                  (item) => item.value !== "shell" || policy?.shell_enabled,
                ).map(({ value, label, description }) => (
                  <button
                    key={value}
                    type="button"
                    disabled={value === "http_call" && origins.length === 0}
                    onClick={() => handleTypeChange(value)}
                    className={`text-left px-4 py-3 rounded-xl border transition-all duration-150 disabled:opacity-50 disabled:cursor-not-allowed ${
                      type === value
                        ? "border-[#6366F1] bg-indigo-50 shadow-sm"
                        : "border-[#E5E7EB] bg-white hover:bg-gray-50 hover:border-gray-300"
                    }`}
                  >
                    <p
                      className={`text-sm font-semibold ${type === value ? "text-[#6366F1]" : "text-[#111827]"}`}
                    >
                      {label}
                    </p>
                    <p className="text-xs text-[#6B7280] mt-0.5">
                      {description}
                    </p>
                  </button>
                ))}
              </div>
            </div>

            <div className="rounded-xl border border-indigo-100 bg-indigo-50 p-4 text-sm text-indigo-950">
              {origins.length ? (
                <>
                  <p className="font-medium">
                    Approved HTTP and callback destinations
                  </p>
                  <ul className="mt-2 space-y-1">
                    {origins.map((origin) => (
                      <li key={origin} className="break-all font-mono text-xs">
                        {origin}
                      </li>
                    ))}
                  </ul>
                </>
              ) : (
                <p>
                  HTTP jobs and callbacks are unavailable until a platform
                  administrator approves an application destination. You can
                  submit a no-op job now.
                </p>
              )}
            </div>

            {/* Payload */}
            <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5">
              <label className="text-xs font-semibold text-[#6B7280] uppercase tracking-wide block mb-3">
                Payload{" "}
                <span className="text-[#9CA3AF] normal-case font-normal">
                  (JSON)
                </span>
              </label>
              <textarea
                value={payload}
                onChange={(e) => setPayload(e.target.value)}
                rows={6}
                className="w-full font-mono text-sm border border-[#E5E7EB] rounded-xl px-4 py-3 focus:outline-none focus:ring-2 focus:ring-indigo-200 focus:border-indigo-300 bg-[#F8FAFC] text-[#111827] resize-none transition"
              />
            </div>

            {/* Options */}
            <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5 space-y-4">
              <label className="text-xs font-semibold text-[#6B7280] uppercase tracking-wide block">
                Options
              </label>
              <div className="grid grid-cols-2 gap-4">
                <div>
                  <label className="text-xs font-medium text-[#374151] block mb-1.5">
                    Max Retries
                  </label>
                  <input
                    type="number"
                    min={0}
                    max={10}
                    value={maxRetries}
                    onChange={(e) => setMaxRetries(Number(e.target.value))}
                    className="w-full border border-[#E5E7EB] rounded-xl px-3 py-2.5 text-sm text-[#111827] focus:outline-none focus:ring-2 focus:ring-indigo-200 focus:border-indigo-300 transition"
                  />
                </div>
                <div>
                  <label className="text-xs font-medium text-[#374151] block mb-1.5">
                    Timeout (seconds)
                  </label>
                  <input
                    type="number"
                    min={1}
                    max={3600}
                    value={timeoutSeconds}
                    onChange={(e) => setTimeoutSeconds(Number(e.target.value))}
                    className="w-full border border-[#E5E7EB] rounded-xl px-3 py-2.5 text-sm text-[#111827] focus:outline-none focus:ring-2 focus:ring-indigo-200 focus:border-indigo-300 transition"
                  />
                </div>
              </div>
              <div>
                <label className="text-xs font-medium text-[#374151] block mb-1.5">
                  Callback URL{" "}
                  <span className="text-[#9CA3AF]">(optional)</span>
                </label>
                <input
                  type="url"
                  disabled={origins.length === 0}
                  value={callbackUrl}
                  onChange={(e) => setCallbackUrl(e.target.value)}
                  placeholder="https://example.com/webhook"
                  className="w-full border border-[#E5E7EB] rounded-xl px-3 py-2.5 text-sm text-[#111827] placeholder-[#9CA3AF] focus:outline-none focus:ring-2 focus:ring-indigo-200 focus:border-indigo-300 transition"
                />
              </div>
            </div>

            <button
              type="submit"
              disabled={submitting || !applicationID}
              className="w-full flex items-center justify-center gap-2 py-3 bg-[#6366F1] text-white font-semibold rounded-xl hover:bg-indigo-700 transition-colors disabled:opacity-60 disabled:cursor-not-allowed text-sm"
            >
              <Send size={15} />
              {submitting ? "Submitting…" : "Submit Job"}
            </button>
          </form>
        </div>
      </main>
    </div>
  );
}
