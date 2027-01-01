import Link from "next/link";
import { Job } from "../lib/types";
import StatusBadge from "./StatusBadge";

function fmt(iso: string) {
  return new Date(iso).toLocaleString(undefined, {
    month: "short", day: "numeric", hour: "2-digit", minute: "2-digit",
  });
}

const TYPE_COLORS: Record<string, string> = {
  noop:     "bg-gray-100 text-gray-600",
  http_call: "bg-blue-50 text-blue-700",
  shell:    "bg-violet-50 text-violet-700",
};

function JobRow({ job }: { job: Job }) {
  const finished = job.status === "completed" || job.status === "failed";
  const turnaround = Math.round(
    (new Date(job.updated_at).getTime() - new Date(job.created_at).getTime()) / 1000,
  );
  return (
    <tr className="group hover:bg-[#f5faf7] transition-colors">
      <td className="px-5 py-3.5">
        <Link
          href={`/jobs/${job.id}?team_id=${job.team_id}`}
          className="font-mono text-xs text-[#64716c] hover:text-[#256b55] transition-colors"
        >
          {job.id.slice(0, 8)}
        </Link>
      </td>
      <td className="px-5 py-3.5">
        <span className={`inline-flex items-center px-2 py-0.5 rounded-md text-xs font-medium ${TYPE_COLORS[job.type] ?? "bg-gray-100 text-gray-600"}`}>
          {job.type}
        </span>
      </td>
      <td className="px-5 py-3.5 text-sm">{job.application_name}</td>
      <td className="px-5 py-3.5"><StatusBadge status={job.status} /></td>
      <td className="px-5 py-3.5 text-sm text-[#6B7280]">
        {finished ? `${turnaround}s` : "—"}
      </td>
      <td className="px-5 py-3.5 text-sm text-[#6B7280]">{fmt(job.created_at)}</td>
      <td className="px-5 py-3.5 text-sm text-[#6B7280]">{fmt(job.updated_at)}</td>
      <td className="px-5 py-3.5">
        <Link
          href={`/jobs/${job.id}?team_id=${job.team_id}`}
          className="text-xs font-semibold text-[#256b55] opacity-0 group-hover:opacity-100 focus:opacity-100 transition-opacity hover:underline"
        >
          View →
        </Link>
      </td>
    </tr>
  );
}

export default function JobTable({ jobs }: { jobs: Job[] }) {
  if (jobs.length === 0) {
    return (
      <div className="py-16 flex flex-col items-center gap-3 text-center">
        <div className="w-12 h-12 rounded-2xl bg-[#e9f5f0] flex items-center justify-center text-[#256b55] text-xl">✓</div>
        <p className="text-sm font-medium text-[#111827]">No jobs found</p>
        <p className="text-xs text-[#6B7280]">Submit your first job to get started.</p>
      </div>
    );
  }
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-left">
        <thead>
          <tr className="border-b border-[#e3e9e6] bg-[#fafcfb]">
            {["Job ID", "Type", "Application", "Status", "Turnaround", "Created", "Updated", ""].map((h) => (
              <th key={h} className="px-5 py-3 text-[11px] font-semibold text-[#64716c] uppercase tracking-[.08em] whitespace-nowrap">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="divide-y divide-[#F3F4F6]">
          {jobs.map((job) => (
            <JobRow key={job.id} job={job} />
          ))}
        </tbody>
      </table>
    </div>
  );
}
