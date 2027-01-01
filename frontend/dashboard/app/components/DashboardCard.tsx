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
    <div className="surface p-5 transition-all duration-150 hover:-translate-y-0.5 hover:shadow-[0_10px_30px_rgba(35,70,57,.07)]">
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
      <p className="text-[32px] font-semibold text-[#15211d] leading-none tracking-[-.04em]">{value}</p>
      <p className="text-sm font-semibold text-[#52615b] mt-2">{title}</p>
      {description && (
        <p className="text-xs text-[#8a9691] mt-1">{description}</p>
      )}
    </div>
  );
}
