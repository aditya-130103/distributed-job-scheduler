// Process health only: dependency outages must not restart the dashboard.
export const dynamic = "force-dynamic";

export function GET() {
  return new Response("ok\n", {
    headers: {
      "Content-Type": "text/plain; charset=utf-8",
      "Cache-Control": "no-store",
    },
  });
}
