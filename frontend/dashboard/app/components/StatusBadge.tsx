import { JobStatus } from "../lib/types";

const config: Record<JobStatus, { label: string; classes: string }> = {
  pending:   { label: "Pending",   classes: "bg-[#FEF3C7] text-[#92400E]" },
  running:   { label: "Running",   classes: "bg-[#DBEAFE] text-[#1D4ED8]" },
  completed: { label: "Completed", classes: "bg-[#D1FAE5] text-[#065F46]" },
  failed:    { label: "Failed",    classes: "bg-[#FEE2E2] text-[#991B1B]" },
  cancelled: { label: "Cancelled", classes: "bg-[#E5E7EB] text-[#374151]" },
};

export default function StatusBadge({ status }: { status: JobStatus }) {
  const { label, classes } = config[status] ?? config.pending;
  return (
    <span className={`inline-flex items-center px-2.5 py-0.5 rounded-full text-xs font-medium ${classes}`}>
      {label}
    </span>
  );
}
