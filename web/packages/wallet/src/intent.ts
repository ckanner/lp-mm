import { keccak, type MessageKey } from "@lpmm/contracts/wallet";
import { Unsent } from "./issue";

/** Where the number of a customer is kept. Who that is cannot be read there. */
export function placeOf(kind: string, uid: string): string {
  const digest = keccak(uid).slice(0, 2);
  return `lpmm:${kind}:wallet:${digest.map((part) => part.toString(16).padStart(16, "0")).join("")}`;
}

/** Whether this browser lets one tab wait for the other. */
export const queues = () => "locks" in navigator;

/** Whether this browser remembers a number, for all of its tabs. Otherwise nothing may be sent. */
export function keeps(kind: string): boolean {
  if (!queues()) return false;
  const key = `lpmm:${kind}:check`;
  try {
    localStorage.setItem(key, "1");
    localStorage.removeItem(key);
    return true;
  } catch {
    return false;
  }
}

// How long a confirmation waits for that of another tab. The order has its own limits: a quote
// and a code are checked again once the turn comes.
const longest = 15000;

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
export function createIntent<T>(keyOf: () => string, storage: MessageKey) {
  let inLine = false;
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
    try {
      localStorage.setItem(keyOf(), entry.id);
    } catch (error) {
      throw new Unsent(storage, error);
    }
    return entry;
  }
  /**
   * One tab after the other. Two that send in the same moment would not see the number of
   * each other yet, and make two. Whoever waited has to read the number on disk again. It does
   * not wait for ever: the other tab may be asleep. Without Web Locks nothing is sent at all.
   */
  async function alone<R>(run: () => Promise<R>): Promise<R> {
    let begun = false;
    const limit = new AbortController();
    const timer = setTimeout(() => limit.abort(), longest);
    inLine = true;
    try {
      return await navigator.locks.request(keyOf(), { signal: limit.signal }, () => {
        begun = true;
        clearTimeout(timer);
        return run();
      });
    } catch (error) {
      throw begun ? error : new Unsent(queues() ? "form.queued" : "form.locks", error);
    } finally {
      inLine = false;
    }
  }
  /**
   * Whether this tab is in line, or sending. The page stays as it is then: nobody may look at
   * the order of the other tab, and go on from there, with a confirmation still to be sent.
   */
  const queued = () => inLine;
  return { kept, claim, alone, queued };
}
