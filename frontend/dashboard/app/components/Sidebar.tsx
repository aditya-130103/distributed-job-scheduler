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
    <aside className="w-60 min-h-screen bg-white border-r border-[#E5E7EB] flex flex-col py-6 px-3 gap-0.5 shrink-0">
      <div className="px-4 mb-8">
        <div className="flex items-center gap-2.5">
          <div className="w-7 h-7 rounded-lg bg-[#6366F1] flex items-center justify-center">
            <span className="text-white text-xs font-bold">JS</span>
          </div>
          <span className="text-[15px] font-bold text-[#111827] tracking-tight">
            Job Scheduler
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
                className={`flex items-center gap-3 px-3 py-2 rounded-lg text-sm font-medium transition-all duration-150 ${
                  active
                    ? "bg-indigo-50 text-[#6366F1]"
                    : "text-[#6B7280] hover:bg-gray-50 hover:text-[#111827]"
                }`}
              >
                <Icon size={16} strokeWidth={active ? 2.5 : 2} />
                {label}
              </Link>
            );
          })}
      </nav>

      <div className="mt-auto px-3 py-3 rounded-xl bg-gray-50 border border-[#E5E7EB]">
        <p className="text-xs font-medium text-[#111827]">
          Distributed Scheduler
        </p>
        <p className="text-xs text-[#6B7280] mt-0.5">Team job platform</p>
      </div>
    </aside>
  );
}
