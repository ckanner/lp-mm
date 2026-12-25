import type { Session } from "@lpmm/contracts/session";
import { picture, type Sheet } from "./picture";
import { bounded } from "./reply";

export type Area = "platform" | "ops";
export type Reply = Readonly<{ status: number; body: string; sheet?: Sheet }>;
export type Options = Readonly<{
  body?: string;
  signal?: AbortSignal;
  account?: string;
  query?: URLSearchParams;
  csv?: boolean;
}>;
export class SignInRequired extends Error {}
export class RateLimited extends Error {}

// A company tells more about itself than fits into an ordinary reply.
const dossier = /^\/wallet\/(?:applications\/[A-Za-z0-9_-]+|field-views)$/;
function room(area: Area, path: string, exports: boolean) {
  if (exports) return 12 * 1024 * 1024;
  return area === "ops" && dossier.test(path) ? 512 * 1024 : 65536;
}

export async function send(
  area: Area,
  path: string,
  input: Options,
  session?: Session,
): Promise<Reply> {
  if (!/^\/[A-Za-z0-9_-]+(?:\/[A-Za-z0-9_-]+)*$/.test(path)) throw new Error("服务路径无效");
  const write = input.body !== undefined;
  // The one place that answers with a picture of a document.
  const views = area === "ops" && path === "/wallet/attachment-views" && write;
  const special = input.csv ? "text/csv, " : views ? "image/png, " : "";
  const headers: Record<string, string> = { Accept: `${special}application/json` };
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
  const late = new AbortController();
  const within = (ms: number) => {
    const timeout = AbortSignal.timeout(ms);
    timeout.addEventListener("abort", () => {
      if (timeout === own) late.abort(timeout.reason);
    });
    return timeout;
  };
  let own = within(10000);
  const signal = input.signal ? AbortSignal.any([input.signal, late.signal]) : late.signal;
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
  if (views && response.status === 200 && response.headers.get("content-type") === "image/png") {
    // It is drawn. Over a slow line the largest one takes most of a minute.
    own = within(60000);
    return picture(response);
  }
  const forExport = area === "ops" && path === "/balances/export" && write && !query;
  const limit = response.status === 200 ? room(area, path, forExport) : 65536;
  const { type, body } = await bounded(response, limit);
  if (type !== (input.csv && response.status === 200 ? "text/csv" : "application/json"))
    throw new Error("响应类型不符");
  return { status: response.status, body };
}
