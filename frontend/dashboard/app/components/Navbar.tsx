import { RefreshCw } from "lucide-react";

interface NavbarProps {
  title: string;
  subtitle?: string;
  refreshing?: boolean;
}

export default function Navbar({ title, subtitle, refreshing }: NavbarProps) {
  return (
    <header className="px-5 py-5 sm:px-8 sm:py-7 flex items-center justify-between shrink-0">
      <div>
        <h1 className="text-2xl font-semibold text-[#15211d] leading-tight tracking-[-0.02em]">{title}</h1>
        {subtitle && (
          <p className="text-sm text-[#64716c] mt-1.5 flex items-center gap-1.5">
            {refreshing && <RefreshCw size={12} className="animate-spin" />}
            {subtitle}
          </p>
        )}
      </div>

    </header>
  );
}
