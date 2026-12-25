import { isToken } from "./api";
import { type Page, pageAt } from "./route";

/** What the link of a letter carries. It lives in the memory of this page only. */
export type Link = Readonly<{
  /** Tells two letters of the same page apart. */
  id: number;
  page: Linked;
  token: string;
  /** The session that the server refused it from. */
  refused?: string;
}>;
const linked = ["verifyEmail", "resetPassword", "changeEmail", "recovery", "recipients"] as const;
export type Linked = (typeof linked)[number];

export type Links = Readonly<{
  read: () => Link | undefined;
  subscribe: (listener: () => void) => () => void;
  /** The server did not accept it from this session. Another one may still use it. */
  refuse: (id: number, csrf: string) => void;
  /** Used or not wanted. A letter that was opened meanwhile stays. */
  drop: (id: number) => void;
}>;

const isLinked = (page: Page | undefined): page is Linked => linked.some((name) => name === page);

/**
 * Takes the token out of the address before anything else can see it. Create it
 * before the page is mounted: listeners of the window run in the order in which
 * they were added, and a page that sees the token first would drop it.
 */
export function createLinks(life?: AbortSignal): Links {
  let link: Link | undefined;
  let count = 0;
  const listeners = new Set<() => void>();
  function publish(next: Link | undefined) {
    link = next;
    for (const listener of listeners) listener();
  }
  function capture() {
    const { hash, pathname, search } = window.location;
    const [path, query] = hash.split("?") as [string, string?];
    if (query === undefined) return;
    window.history.replaceState(null, "", `${pathname}${search}${path}`);
    const page = pageAt(path);
    const token = new URLSearchParams(query).get("token");
    if (isLinked(page) && token && isToken(token)) publish({ id: ++count, page, token });
  }
  capture();
  window.addEventListener("hashchange", capture, life ? { signal: life } : {});
  return {
    read: () => link,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    refuse(id, csrf) {
      if (link?.id === id) publish({ ...link, refused: csrf });
    },
    drop(id) {
      if (link?.id === id) publish(undefined);
    },
  };
}
