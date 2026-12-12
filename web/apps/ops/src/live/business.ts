import * as wire from "@lpmm/contracts/operations";
import type { Access } from "@lpmm/session/identity";
import { businessTime, utcTime } from "@lpmm/ui/BusinessTime";
import { useEffect, useRef, useState } from "react";
import { authorized } from "./transactions";

type Snapshot = ReturnType<typeof wire.businessContext>;
export function verifyContext(body: string, entity: string, previous?: Snapshot) {
  const snapshot = wire.read(wire.businessContext, body);
  wire.requireShape(snapshot.entity === entity);
  if (previous) {
    wire.requireShape(
      snapshot.asOf >= previous.asOf && BigInt(snapshot.revision) >= BigInt(previous.revision),
    );
    wire.requireShape(snapshot.revision !== previous.revision || snapshot.zone === previous.zone);
  }
  return { clock: businessTime(snapshot.zone), snapshot };
}
type Calendar = ReturnType<typeof verifyContext>;
export function useCalendar(access: Access, hasPage: boolean) {
  const enabled = hasPage && authorized(access, "OPS_CONTEXT");
  const [state, show] = useState<Calendar | "failed" | "loading">("loading");
  const last = useRef<Snapshot | undefined>(undefined);
  useEffect(() => {
    if (!enabled || state !== "loading") return;
    const controller = new AbortController(),
      { signal } = controller;
    async function read() {
      try {
        const response = await access.request("/context", { signal });
        if (signal.aborted) return;
        wire.requireShape(response.status === 200);
        const checked = verifyContext(response.body, access.profile.organization, last.current);
        last.current = checked.snapshot;
        show(checked);
      } catch {
        if (!signal.aborted) show("failed");
      }
    }
    read();
    return () => controller.abort();
  }, [access, enabled, state]);
  function reload() {
    show("loading");
  }
  return { calendar: enabled ? state : { clock: utcTime, snapshot: undefined }, reload };
}
