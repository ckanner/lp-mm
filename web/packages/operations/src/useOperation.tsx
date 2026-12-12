import { useEffect, useRef, useState } from "react";

type Response<T> = { operationId: string; result: T };
type Run<T> = (id: string) => Promise<Response<T> | undefined>;
type Phase = "idle" | "writing" | "unknown" | "reading";

// Keep the operation locked until the scoped reader verifies the same ID.
// In particular a lost acknowledgement never becomes a second write.
export function useOperation<T>(lookup: Run<T>, onResult: (response: Response<T>) => void) {
  const alive = useRef(true);
  const pending = useRef<string | undefined>(undefined);
  const busy = useRef(false);
  const [phase, setPhase] = useState<Phase>("idle");
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  async function run(id: string, request: Run<T>, state: "writing" | "reading") {
    busy.current = true;
    pending.current = id;
    setPhase(state);
    let reply: Response<T> | undefined;
    try {
      reply = await request(id);
    } catch {
      reply = undefined;
    }
    if (!alive.current) return;
    busy.current = false;
    if (reply?.operationId !== id) {
      setPhase("unknown");
      return;
    }
    pending.current = undefined;
    setPhase("idle");
    onResult(reply);
  }
  function submit(write: Run<T>) {
    if (pending.current) return;
    return run(crypto.randomUUID(), write, "writing");
  }
  function recover() {
    const id = pending.current;
    if (!id || busy.current) return;
    return run(id, lookup, "reading");
  }
  return { phase, submit, recover, id: pending.current, locked: phase !== "idle" };
}
export function Progress({
  operation,
}: {
  operation: { phase: Phase; recover: () => void; id: string | undefined };
}) {
  if (operation.phase === "idle") return null;
  return (
    <div className="ops-progress" role="status">
      <strong>
        {operation.phase === "writing"
          ? "正在提交"
          : operation.phase === "reading"
            ? "正在核对原操作"
            : "结果待核实，请按原操作号查询"}
      </strong>
      <span>操作号　{operation.id}</span>
      {operation.phase === "unknown" && (
        <button className="ops-secondary" type="button" onClick={operation.recover}>
          查询原操作
        </button>
      )}
    </div>
  );
}
