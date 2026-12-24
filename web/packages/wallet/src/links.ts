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
const linked = ["verifyEmail", "resetPassword", "changeEmail", "recovery"] as const;
export type Linked = (typeof linked)[number];

export type Links = Readonly<{
  read: () => Link | undefined;
  subscribe: (listener: () => void) => () => void;
  /** The server did not accept it from this session. Another one may still use it. */
  refuse: (csrf: string) => void;
  drop: () => void;
}>;

const isLinked = (page: Page | undefined): page is Linked => linked.some((name) => name === page);

/** Takes the token out of the address before anything else can see it. */
export function createLinks(): Links {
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
  return {
    read: () => link,
    subscribe(listener) {
      listeners.add(listener);
      // The capture phase comes first. Any other listener sees a clean address.
      if (listeners.size === 1) window.addEventListener("hashchange", capture, true);
      return () => {
        listeners.delete(listener);
        if (listeners.size === 0) window.removeEventListener("hashchange", capture, true);
      };
    },
    refuse(csrf) {
      if (link) publish({ ...link, refused: csrf });
    },
    drop: () => publish(undefined),
  };
}
