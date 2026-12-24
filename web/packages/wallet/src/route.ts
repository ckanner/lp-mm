import { useSyncExternalStore } from "react";
import type { Session } from "./api";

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
  // Opened from the account page or from a letter, never from the menu.
  resetPassword: "/reset-password",
  changePassword: "/change-password",
  changeEmail: "/change-email",
  fundPassword: "/fund-password",
  authenticator: "/authenticator",
} as const;
export type Page = keyof typeof paths;
export const pages = Object.keys(paths) as readonly Page[];
type Open = readonly [Page, ...Page[]];

export function hrefOf(page: Page) {
  return `#${paths[page]}`;
}

/** The page of a fragment without its query. */
export function pageAt(path: string): Page | undefined {
  return pages.find((name) => hrefOf(name) === path);
}

const settings = ["changePassword", "changeEmail"] as const;
const secured = [...settings, "fundPassword", "authenticator", "recovery"] as const;

function standing(session: Session | undefined): Open {
  if (!session) return ["signIn", "register", "forgotPassword", "resetPassword"];
  if (session.scope !== "FULL") return ["recovery"];
  if (session.kycStatus === "SUSPENDED") return ["suspended"];
  if (!session.emailVerified) return ["verifyEmail", "account", ...settings];
  if (session.kycStatus !== "ACTIVE") return ["onboarding", "account", ...secured];
  return ["assets", "deposit", "withdraw", "convert", "transactions", "account", ...secured];
}

/**
 * The pages this visitor may open. The first one is where they land. A letter
 * puts its own page first. Only a full session can use one, except for the
 * password reset, which needs none.
 */
export function allowed(session: Session | undefined, letter?: Page): Open {
  const open = standing(session);
  const usable = session?.scope === "FULL" && session.kycStatus !== "SUSPENDED";
  return letter && (usable || letter === "resetPassword") ? [letter, ...open] : open;
}

const hidden: readonly Page[] = ["resetPassword", ...secured];

/** The pages of the menu, and the entry that a page belongs to. */
export function menu(session: Session | undefined): readonly Page[] {
  return standing(session).filter((page) => !hidden.includes(page));
}
export function entryOf(page: Page | "missing"): Page | "missing" {
  return secured.some((name) => name === page) ? "account" : page;
}

/** The server decides again on every request. This only picks what to show. */
export function resolve(
  hash: string,
  session: Session | undefined,
  letter?: Page,
): Page | "missing" {
  const open = allowed(session, letter);
  const [path] = hash.split("?") as [string];
  if (["", "#", "#/"].includes(path)) return open[0];
  const page = pageAt(path);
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

/** Leaves a finished form behind, so that going back does not reopen it. */
export function replacePage(page: Page) {
  window.history.replaceState(null, "", hrefOf(page));
  window.dispatchEvent(new Event("hashchange"));
}
