import { RefreshCw } from "lucide-react";

interface NavbarProps {
  title: string;
  subtitle?: string;
  refreshing?: boolean;
}

export default function Navbar({ title, subtitle, refreshing }: NavbarProps) {
  return (
    <header className="h-16 bg-white border-b border-[#E5E7EB] px-6 flex items-center justify-between shrink-0">
      <div>
        <h1 className="text-[18px] font-semibold text-[#111827] leading-tight">{title}</h1>
        {subtitle && (
          <p className="text-xs text-[#6B7280] mt-0.5 flex items-center gap-1.5">
            {refreshing && <RefreshCw size={10} className="animate-spin" />}
            {subtitle}
          </p>
        )}
      </div>

    </header>
  );
}
