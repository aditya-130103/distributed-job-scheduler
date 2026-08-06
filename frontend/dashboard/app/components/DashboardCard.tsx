import { ReactNode } from "react";
import { TrendingUp } from "lucide-react";

interface DashboardCardProps {
  title: string;
  value: number | string;
  icon: ReactNode;
  iconBg: string;
  description?: string;
  trend?: string;
}

export default function DashboardCard({
  title,
  value,
  icon,
  iconBg,
  description,
  trend,
}: DashboardCardProps) {
  return (
    <div className="bg-white rounded-2xl border border-[#E5E7EB] p-5 hover:shadow-md transition-shadow duration-150">
      <div className="flex items-start justify-between mb-4">
        <div className={`w-10 h-10 rounded-xl flex items-center justify-center ${iconBg}`}>
          {icon}
        </div>
        {trend && (
          <div className="flex items-center gap-1 text-xs font-medium text-[#10B981]">
            <TrendingUp size={12} />
            {trend}
          </div>
        )}
      </div>
      <p className="text-[32px] font-bold text-[#111827] leading-none tracking-tight">{value}</p>
      <p className="text-sm font-medium text-[#6B7280] mt-1.5">{title}</p>
      {description && (
        <p className="text-xs text-[#9CA3AF] mt-1">{description}</p>
      )}
    </div>
  );
}
