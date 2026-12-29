import { Suspense } from "react";
import type { Metadata } from "next";
import { Inter } from "next/font/google";
import "./globals.css";
import AccessProvider from "./components/AccessProvider";

const inter = Inter({ subsets: ["latin"] });

export const metadata: Metadata = {
  title: "Job Scheduler",
  description: "Distributed Job Scheduler Dashboard",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en" className={inter.className}>
      <body className="bg-[#F8FAFC] text-gray-900 min-h-screen">
        <Suspense fallback={<main className="p-12">Loading…</main>}><AccessProvider>{children}</AccessProvider></Suspense>
      </body>
    </html>
  );
}
