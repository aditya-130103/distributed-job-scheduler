import { Suspense } from "react";
import type { Metadata } from "next";
import { Inter } from "next/font/google";
import "./globals.css";
import AccessProvider from "./components/AccessProvider";

const inter = Inter({ subsets: ["latin"] });

export const metadata: Metadata = {
  title: "Scheduler · Operations Console",
  description: "Operate durable jobs, applications and team access",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en" className={inter.className}>
      <body className="min-h-screen">
        <Suspense fallback={<main className="p-12">Loading…</main>}><AccessProvider>{children}</AccessProvider></Suspense>
      </body>
    </html>
  );
}
