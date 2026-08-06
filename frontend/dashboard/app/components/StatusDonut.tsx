"use client";

import { PieChart, Pie, Cell, Tooltip, ResponsiveContainer } from "recharts";
import { Job, JobStatus } from "../lib/types";

const STATUS_COLORS: Record<JobStatus, string> = {
  pending:   "#F59E0B",
  running:   "#6366F1",
  completed: "#10B981",
  failed:    "#EF4444",
  cancelled: "#9CA3AF",
};

const STATUS_LABELS: Record<JobStatus, string> = {
  pending:   "Pending",
  running:   "Running",
  completed: "Completed",
  failed:    "Failed",
  cancelled: "Cancelled",
};

export default function StatusDonut({ jobs }: { jobs: Job[] }) {
  if (jobs.length === 0) {
    return (
      <div className="h-40 flex items-center justify-center text-gray-400 text-sm">
        No data yet
      </div>
    );
  }

  const counts = jobs.reduce<Record<JobStatus, number>>(
    (acc, job) => { acc[job.status] = (acc[job.status] ?? 0) + 1; return acc; },
    { pending: 0, running: 0, completed: 0, failed: 0, cancelled: 0 },
  );

  const data = (Object.entries(counts) as [JobStatus, number][])
    .filter(([, v]) => v > 0)
    .map(([status, value]) => ({ status, value, label: STATUS_LABELS[status] }));

  return (
    <div className="flex items-center gap-4">
      <ResponsiveContainer width={120} height={120}>
        <PieChart>
          <Pie
            data={data}
            dataKey="value"
            innerRadius={34}
            outerRadius={54}
            paddingAngle={2}
            strokeWidth={0}
          >
            {data.map((entry, i) => (
              <Cell key={i} fill={STATUS_COLORS[entry.status]} />
            ))}
          </Pie>
          <Tooltip
            content={({ active, payload }) => {
              if (!active || !payload?.length) return null;
              const d = payload[0].payload;
              return (
                <div className="bg-white border border-gray-100 shadow-sm rounded-lg px-3 py-2 text-xs">
                  <p className="font-medium text-gray-800">{d.label}</p>
                  <p className="text-gray-500">{d.value} jobs</p>
                </div>
              );
            }}
          />
        </PieChart>
      </ResponsiveContainer>

      <div className="flex flex-col gap-1.5 min-w-0">
        {data.map(({ status, value, label }) => (
          <div key={status} className="flex items-center gap-2 text-xs">
            <span
              className="w-2 h-2 rounded-full shrink-0"
              style={{ backgroundColor: STATUS_COLORS[status] }}
            />
            <span className="text-gray-600 w-20">{label}</span>
            <span className="font-medium text-gray-800">{value}</span>
          </div>
        ))}
      </div>
    </div>
  );
}
