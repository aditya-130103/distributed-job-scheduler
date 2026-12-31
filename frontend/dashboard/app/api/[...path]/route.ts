export const dynamic = "force-dynamic";
export const runtime = "nodejs";
const uuid = "[0-9a-fA-F-]{36}";
const routes: Record<string, RegExp[]> = {
  GET: [
    /^auth\/(login|callback)$/,
    /^(me|teams|jobs|jobs\/summary|directory|platform\/teams)$/,
    new RegExp(`^teams/${uuid}/(applications|members|audit)$`),
    new RegExp(`^teams/${uuid}/applications/${uuid}/(keys|webhook-keys)$`),
    new RegExp(`^jobs/${uuid}(/(notification|attempts))?$`),
  ],
  POST: [
    /^auth\/logout$/,
    /^jobs$/,
    /^platform\/teams$/,
    new RegExp(
      `^teams/${uuid}/applications/${uuid}/webhook-keys/${uuid}/activate$`,
    ),
    new RegExp(`^platform/teams/${uuid}/first-owner$`),
    new RegExp(`^teams/${uuid}/applications(/${uuid}/(keys|webhook-keys))?$`),
    new RegExp(`^jobs/${uuid}/(cancel|notification/replay)$`),
  ],
  PUT: [new RegExp(`^jobs/${uuid}$`), new RegExp(`^teams/${uuid}/members$`)],
  PATCH: [new RegExp(`^teams/${uuid}/applications/${uuid}$`)],
  DELETE: [
    new RegExp(`^teams/${uuid}/members/${uuid}$`),
    new RegExp(
      `^teams/${uuid}/applications/${uuid}/(keys|webhook-keys)/${uuid}$`,
    ),
  ],
};
async function proxy(
  request: Request,
  context: { params: Promise<{ path: string[] }> },
) {
  const path = (await context.params).path.join("/");
  if (!routes[request.method]?.some((pattern) => pattern.test(path)))
    return Response.json({ error: "route not found" }, { status: 404 });
  const headers = new Headers();
  for (const name of [
    "authorization",
    "cookie",
    "origin",
    "x-csrf-token",
    "content-type",
    "idempotency-key",
  ]) {
    const value = request.headers.get(name);
    if (value !== null) headers.set(name, value);
  }
  // Fixed destination; Go authenticates the session or scoped application key.
  let body: Uint8Array | undefined;
  if (request.method !== "GET" && request.method !== "HEAD" && request.body) {
    const reader = request.body.getReader();
    const chunks: Uint8Array[] = [];
    let size = 0;
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      size += value.length;
      if (size > 1024 * 1024) {
        await reader.cancel();
        return Response.json(
          { error: "request body exceeds 1 MiB" },
          { status: 413 },
        );
      }
      chunks.push(value);
    }
    body = new Uint8Array(size);
    let offset = 0;
    for (const chunk of chunks) {
      body.set(chunk, offset);
      offset += chunk.length;
    }
  }
  try {
    const target = new URL(
      path,
      (process.env.API_URL ?? "http://localhost:3001") + "/",
    );
    target.search = new URL(request.url).search;
    const upstream = await fetch(target, {
      method: request.method,
      headers,
      body: body as BodyInit | undefined,
      cache: "no-store",
      redirect: "manual",
      signal: AbortSignal.timeout(20000),
    });
    const output = new Headers({
      "Cache-Control": "private, no-store",
      Vary: "Cookie, Authorization",
      "Referrer-Policy": "no-referrer",
    });
    for (const name of [
      "content-type",
      "location",
      "x-request-id",
      "idempotency-replayed",
    ]) {
      const value = upstream.headers.get(name);
      if (value) output.set(name, value);
    }
    for (const cookie of upstream.headers.getSetCookie())
      output.append("set-cookie", cookie);
    return new Response(upstream.body, {
      status: upstream.status,
      headers: output,
    });
  } catch {
    return Response.json(
      { error: "scheduler unavailable" },
      { status: 503, headers: { "Cache-Control": "no-store" } },
    );
  }
}
export {
  proxy as GET,
  proxy as POST,
  proxy as PUT,
  proxy as PATCH,
  proxy as DELETE,
};
