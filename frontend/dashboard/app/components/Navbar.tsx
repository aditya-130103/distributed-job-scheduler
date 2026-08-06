import { Bell, Search, RefreshCw } from "lucide-react";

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

      <div className="flex items-center gap-3">
        <div className="relative hidden sm:block">
          <Search size={14} className="absolute left-3 top-1/2 -translate-y-1/2 text-[#6B7280]" />
          <input
            type="text"
            placeholder="Search jobs…"
            className="pl-8 pr-4 py-2 text-sm border border-[#E5E7EB] rounded-lg bg-[#F8FAFC] text-[#111827] placeholder-[#9CA3AF] focus:outline-none focus:ring-2 focus:ring-indigo-200 focus:border-indigo-300 w-52 transition"
          />
        </div>

        <button className="relative w-9 h-9 flex items-center justify-center rounded-lg border border-[#E5E7EB] bg-white hover:bg-gray-50 transition-colors">
          <Bell size={15} className="text-[#6B7280]" />
          <span className="absolute top-1.5 right-1.5 w-1.5 h-1.5 bg-[#6366F1] rounded-full" />
        </button>

        <div className="w-8 h-8 rounded-full bg-[#6366F1] flex items-center justify-center text-white text-xs font-semibold">
          A
        </div>
      </div>
    </header>
  );
}
