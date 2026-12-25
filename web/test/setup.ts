import "@testing-library/jest-dom/vitest";
import { cleanup, configure } from "@testing-library/react";
import { afterEach, beforeEach } from "vitest";

// Lazy screen modules may still be transforming on a cold CI worker.
// Wait for the actual role in the DOM. Trading deadlines use injected clocks.
configure({ asyncUtilTimeout: 4000 });
afterEach(cleanup);

/**
 * Web Locks, which jsdom does not have: for each name, one after the other. A lock that is free
 * is given at once. A browser takes a moment for that, which the browser tests go through.
 */
function createLocks() {
  const lines = new Map<string, Promise<unknown>>();
  function request<T>(name: string, { signal }: { signal: AbortSignal }, run: () => Promise<T>) {
    const before = lines.get(name);
    const mine = new Promise<T>((resolve, reject) => {
      let begun = false;
      function begin() {
        if (signal.aborted) return;
        begun = true;
        resolve(run());
      }
      signal.addEventListener("abort", () => {
        if (!begun) reject(signal.reason);
      });
      if (before) before.then(begin);
      else begin();
    });
    const line = Promise.allSettled([before, mine]).then(() => {
      if (lines.get(name) === line) lines.delete(name);
    });
    lines.set(name, line);
    return mine;
  }
  return { request };
}
beforeEach(() => {
  Object.defineProperty(navigator, "locks", { configurable: true, value: createLocks() });
});
