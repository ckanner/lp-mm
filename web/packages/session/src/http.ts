import type { Session } from "@lpmm/contracts/session";

export type Area = "platform" | "ops";
export type Reply = Readonly<{ status: number; body: string }>;
export type Options = Readonly<{
  body?: string;
  signal?: AbortSignal;
  account?: string;
  query?: URLSearchParams;
  csv?: boolean;
}>;
export class SignInRequired extends Error {}
export class RateLimited extends Error {}

async function bounded(response: Response, forExport: boolean) {
  const type = response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
  if (!response.body || !type) throw new Error("响应内容不完整");
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let result = "",
    bytes = 0;
  try {
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) break;
      bytes += chunk.value.byteLength;
      if (bytes > 65536 && (!forExport || bytes > 12 * 1024 * 1024)) throw new Error("响应过大");
      result += decoder.decode(chunk.value, { stream: true });
    }
    return { type, body: result + decoder.decode() };
  } finally {
    await reader.cancel();
  }
}
export async function send(
  area: Area,
  path: string,
  input: Options,
  session?: Session,
): Promise<Reply> {
  if (!/^\/[A-Za-z0-9_-]+(?:\/[A-Za-z0-9_-]+)*$/.test(path)) throw new Error("服务路径无效");
  const write = input.body !== undefined;
  const headers: Record<string, string> = {
    Accept: input.csv ? "text/csv, application/json" : "application/json",
  };
  // A different tab can replace the browser's shared cookie. Bind every
  // protected read (including CSV) to the exact lease that owns this view.
  if (session) headers["X-CSRF-Token"] = session.csrf;
  else if (path !== (write ? "/session/login" : "/session")) throw new SignInRequired();
  if (write) headers["Content-Type"] = "application/json";
  if (input.account) {
    if (!session?.accounts.some((row) => row.id === input.account))
      throw new Error("没有此账户的权限");
    headers["X-Account-ID"] = input.account;
  }
  const prefix = area === "platform" ? "/v1" : "/ops/v1";
  const query = input.query?.size ? `?${input.query}` : "";
  const timeout = AbortSignal.timeout(10000);
  const signal = input.signal ? AbortSignal.any([input.signal, timeout]) : timeout;
  signal.throwIfAborted();
  const response = await fetch(`${prefix}${path}${query}`, {
    method: write ? "POST" : "GET",
    ...(write ? { body: input.body } : {}),
    headers,
    cache: "no-store",
    credentials: "same-origin",
    mode: "same-origin",
    redirect: "error",
    referrerPolicy: "no-referrer",
    signal,
  });
  if (response.status === 401 || response.status === 403) throw new SignInRequired();
  if (response.status === 204) return { status: 204, body: "" };
  const { type, body } = await bounded(
    response,
    area === "ops" && path === "/balances/export" && write && !query && response.status === 200,
  );
  if (type !== (input.csv && response.status === 200 ? "text/csv" : "application/json"))
    throw new Error("响应类型不符");
  return { status: response.status, body };
}
