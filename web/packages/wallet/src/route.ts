import { useSyncExternalStore } from "react";
import type { Session } from "./session";

// The fragment never leaves the browser, so neither the site nor its logs see
// where a customer is. It also needs no extra path on the static site.
const paths = {
  signIn: "/sign-in",
  register: "/register",
  forgotPassword: "/forgot-password",
  verifyEmail: "/verify-email",
  onboarding: "/onboarding",
  recovery: "/recovery",
  suspended: "/suspended",
  assets: "/assets",
  deposit: "/deposit",
  withdraw: "/withdraw",
  convert: "/convert",
  transactions: "/transactions",
  account: "/account",
} as const;
export type Page = keyof typeof paths;
export const pages = Object.keys(paths) as readonly Page[];

export function hrefOf(page: Page) {
  return `#${paths[page]}`;
}

/** The pages this visitor may open. The first one is where they land. */
export function allowed(session: Session | undefined): readonly [Page, ...Page[]] {
  if (!session) return ["signIn", "register", "forgotPassword"];
  if (session.scope !== "FULL") return ["recovery"];
  if (session.kycStatus === "SUSPENDED") return ["suspended"];
  if (!session.emailVerified) return ["verifyEmail", "account"];
  if (session.kycStatus !== "ACTIVE") return ["onboarding", "account"];
  return ["assets", "deposit", "withdraw", "convert", "transactions", "account"];
}

/** The server decides again on every request. This only picks what to show. */
export function resolve(hash: string, session: Session | undefined): Page | "missing" {
  const open = allowed(session);
  const [path] = hash.slice(1).split("?");
  if (!path || path === "/") return open[0];
  const page = pages.find((name) => paths[name] === path);
  if (!page) return "missing";
  return open.includes(page) ? page : open[0];
}

function follow(changed: () => void) {
  window.addEventListener("hashchange", changed);
  return () => window.removeEventListener("hashchange", changed);
}

export function useHash() {
  return useSyncExternalStore(follow, () => window.location.hash);
}
