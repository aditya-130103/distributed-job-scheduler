"use client";

import { useAccess } from "./AccessProvider";
import Link from "next/link";
import { usePathname } from "next/navigation";
import {
  LayoutDashboard,
  BriefcaseBusiness,
  PlusCircle,
  UsersRound,
  Settings,
  Orbit,
} from "lucide-react";

const nav = [
  { label: "Dashboard", href: "/", icon: LayoutDashboard },
  { label: "Jobs", href: "/jobs", icon: BriefcaseBusiness },
  { label: "Submit Job", href: "/jobs/new", icon: PlusCircle },
  { label: "Team Settings", href: "/settings", icon: Settings },
  { label: "Platform", href: "/platform", icon: UsersRound },
];

export default function Sidebar() {
  const pathname = usePathname();
  const { canWrite, canManage, team, user, scope } = useAccess();
  return (
    <aside className="w-[232px] min-h-full bg-[#10231d] text-white flex flex-col py-6 px-3 gap-0.5 shrink-0 max-md:w-[72px]">
      <div className="px-3 mb-8">
        <div className="flex items-center gap-2.5">
          <div className="w-9 h-9 rounded-xl bg-[#d8f3e7] text-[#174c3c] flex items-center justify-center shadow-sm shrink-0">
            <Orbit size={19} strokeWidth={2.4} />
          </div>
          <span className="text-[15px] font-semibold text-white tracking-tight max-md:hidden">
            Scheduler
          </span>
        </div>
      </div>

      <nav className="flex flex-col gap-0.5">
        {nav
          .filter((item) =>
            item.href === "/platform"
              ? user.platform_admin
              : !!team &&
                (item.href !== "/jobs/new" || canWrite) &&
                (item.href !== "/settings" || canManage),
          )
          .map(({ label, href, icon: Icon }) => {
            const active =
              pathname === href || (href !== "/" && pathname.startsWith(href));
            return (
              <Link
                key={href}
                href={
                  href === "/platform"
                    ? href
                    : `${href}?team_id=${scope.teamID}`
                }
                title={label}
                className={`flex items-center gap-3 px-3 py-2.5 rounded-xl text-sm font-medium transition-all duration-150 ${
                  active
                    ? "bg-white/12 text-white shadow-inner"
                    : "text-[#aebdb7] hover:bg-white/7 hover:text-white"
                }`}
              >
                <Icon size={17} strokeWidth={active ? 2.5 : 2} className="shrink-0" />
                <span className="max-md:hidden">{label}</span>
              </Link>
            );
          })}
      </nav>

      <div className="mt-auto mx-1 px-3 py-3 rounded-xl bg-white/6 border border-white/8 max-md:hidden">
        <p className="text-xs font-medium text-[#d8e4df]">Durable by design</p>
        <p className="text-[11px] text-[#839890] mt-1">PostgreSQL · Redis · KEDA</p>
      </div>
    </aside>
  );
}
