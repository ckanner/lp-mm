import { keccak } from "@lpmm/contracts/wallet";

/** Where the number of a customer is kept. Who that is cannot be read there. */
export function placeOf(kind: string, uid: string): string {
  const digest = keccak(uid).slice(0, 2);
  return `lpmm:${kind}:wallet:${digest.map((part) => part.toString(16).padStart(16, "0")).join("")}`;
}

/** Whether this browser remembers a number. Without that, nothing may be sent. */
export function keeps(kind: string): boolean {
  const key = `lpmm:${kind}:check`;
  try {
    localStorage.setItem(key, "1");
    localStorage.removeItem(key);
    return true;
  } catch {
    return false;
  }
}

/**
 * One tab after the other. Two that send in the same moment would not see the number of each
 * other yet, and make two. A browser without locks still has the number on disk.
 */
export function alone<T>(key: string, run: () => Promise<T>): Promise<T> {
  return "locks" in navigator ? navigator.locks.request(key, run) : run();
}

/**
 * The number that this tab has sent, whether it made it, and what went out under it
 * without a clear answer. After a reload that is not known any more.
 */
export type Entry<T> = {
  readonly id: string;
  readonly mine: boolean;
  readonly tried: T[];
  /** A limit was the answer. Whether there is an order under the number is not known. */
  limited?: boolean;
};

/**
 * One intent has one number. It is on disk before the request leaves, and nothing else is:
 * no amount, no target, no secret. So a reload, another tab or the next sign-in of the same
 * customer finds the order again, and a second one cannot come about.
 */
export function createIntent<T>(keyOf: () => string) {
  function kept(): string | undefined {
    try {
      const id = localStorage.getItem(keyOf()) ?? "";
      return /^[0-9a-f-]{36}$/.test(id) ? id : undefined;
    } catch {
      return undefined;
    }
  }
  function claim(entry: Entry<T> | undefined): Entry<T> {
    const id = kept() ?? entry?.id;
    if (!entry || entry.id !== id)
      entry = { id: id ?? crypto.randomUUID(), mine: id === undefined, tried: [] };
    // It throws when the number would not be there after a reload. Nothing is sent then.
    localStorage.setItem(keyOf(), entry.id);
    return entry;
  }
  return { kept, claim };
}
