import { type Decoder, issue, read, requireShape } from "@lpmm/contracts/operations";
import { readSized } from "@lpmm/contracts/walletreview";
import type { Access } from "@lpmm/session/identity";
import { useCallback, useEffect, useState } from "react";

type State<T> = {
  data?: T;
  before?: T | undefined;
  busy: boolean;
  failed?: "missing" | "unavailable";
};

/**
 * Reads one record, and reads it again without taking the page down. What was read
 * before stays on the page meanwhile, and says so if the next attempt fails. What the
 * last reading has replaced is given as well, so that the page can say what has changed.
 */
export function useRecord<T>(
  access: Access,
  path: string,
  decode: Decoder<T>,
  check: (data: T) => void,
) {
  const [spec] = useState(() => ({ access, path, decode, check }));
  const [turn, next] = useState(0);
  const [state, show] = useState<State<T>>({ busy: true });
  // biome-ignore lint/correctness/useExhaustiveDependencies: every turn reads again
  useEffect(() => {
    const controller = new AbortController(),
      { signal } = controller;
    async function load() {
      try {
        const reply = await spec.access.request(spec.path, { signal });
        if (reply.status === 404) {
          requireShape(read(issue, reply.body).code === "NOT_FOUND");
          show({ busy: false, failed: "missing" });
          return;
        }
        requireShape(reply.status === 200);
        const data = readSized(spec.decode, reply.body, 512 * 1024);
        spec.check(data);
        show((prior) => ({ data, before: prior.data, busy: false }));
      } catch {
        if (!signal.aborted) show((prior) => ({ ...prior, busy: false, failed: "unavailable" }));
      }
    }
    load();
    return () => controller.abort();
  }, [spec, turn]);
  const reload = useCallback(() => {
    show((prior) => ({ ...prior, busy: true }));
    next((count) => count + 1);
  }, []);
  return { ...state, reload };
}
