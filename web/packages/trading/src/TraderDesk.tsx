import { type Clock, calibrate, clockStart, isLive, useCountdown } from "@lpmm/ui/Clock";
import { Exposure, type RiskSnapshot } from "@lpmm/ui/Exposure";
import { type ReactNode, useCallback, useEffect, useRef, useState } from "react";
import { acceptControl, type CommandState, type HaltGateway, phaseOf } from "./control";
import { Dealer, type Inquiry } from "./Dealer";
import "./trader.css";

export type { CommandState, HaltGateway } from "./control";
export type RiskGateway = (signal: AbortSignal) => Promise<RiskSnapshot>;

const description = {
  RUNNING: "对冲运行中",
  RECEIVED: "控制端已收到停发请求",
  STOPPING: "各执行端停发中",
  UNKNOWN: "停发状态待核实",
  STOPPED: "全部执行端已停发",
};
const nodeText = { RUNNING: "运行中", STOPPED: "已停发", PENDING: "待确认", UNKNOWN: "待核实" };

function useHalt(port: HaltGateway) {
  const [control, update] = useState(() => port.current());
  const [busy, setBusy] = useState(false);
  const request = useRef<AbortController | null>(null);
  const current = useRef(control);
  const phase = phaseOf(control, port.required);
  const blocked = busy || phase !== "RUNNING";
  useEffect(() => () => request.current?.abort(), []);

  async function run(commandId: string, first: boolean) {
    if (request.current || current.current !== control) return;
    const abort = new AbortController();
    request.current = abort;
    setBusy(true);
    const baseline: CommandState = {
      ...control,
      commandId,
      phase: "UNKNOWN",
      nodes: port.required.map((id) => ({ id, state: "UNKNOWN", at: "" })),
    };
    let received = baseline;
    try {
      const reply = await (first ? port.halt(commandId) : port.inspect(commandId, abort.signal));
      if (acceptControl(baseline, reply)) received = reply;
    } catch {
      // The write may have reached the server. Read its original command only.
      received = baseline;
    }
    if (abort.signal.aborted) return;
    current.current = received;
    request.current = null;
    update(received);
    setBusy(false);
  }
  const stop = (id: string = crypto.randomUUID()) => run(id, true);
  const send = () => (control.commandId ? run(control.commandId, false) : stop());
  return { phase, control, send, stop, busy, blocked };
}

type Frame = {
  inquiries: readonly Inquiry[];
  positions: RiskGateway;
  children?: (blocked: boolean) => ReactNode;
  canReadRisk?: boolean;
};

export function TraderDesk({ port, ...props }: Frame & { port: HaltGateway }) {
  return <TraderConsole {...props} status={useHalt(port)} />;
}

export function TraderConsole({
  inquiries,
  status,
  positions,
  children,
  canReadRisk = true,
  retry,
  declined,
}: Frame & {
  status: ReturnType<typeof useHalt>;
  retry?: (() => void) | undefined;
  declined?: boolean;
}) {
  const [risk, showRisk] = useState(false);
  const { phase, control, send, stop, busy, blocked } = status;
  const initial = phase === "RUNNING";
  return (
    <>
      <aside className="trade-control" aria-label="对冲控制">
        <div>
          {canReadRisk && (
            <button type="button" className="risk-link" onClick={() => showRisk(!risk)}>
              {risk ? "返回报价" : "持仓与敞口"}
            </button>
          )}
          <div className="control-status" data-blocked={blocked}>
            <strong role="status">{busy ? "正在等待控制端回应" : description[phase]}</strong>
            <span>{control.revision === "0" ? "版本待查" : `版本 ${control.revision}`}</span>
          </div>
          <button
            className="halt"
            type="button"
            disabled={busy || phase === "STOPPED"}
            onClick={send}
          >
            {!control.commandId
              ? "一键停止新对冲"
              : phase === "STOPPED"
                ? "已停发"
                : "查询停发进度"}
          </button>
        </div>
        {declined && !busy && (
          <div className="control-alert" role="alert">
            <span>
              {phase === "UNKNOWN" && control.commandId
                ? "本次未受理，请立即以原编号重发或联系他人急停。"
                : "本次未受理，请立即重试或联系他人急停。"}
            </span>
          </div>
        )}
        {retry && (
          <div className="control-alert" role="alert">
            <span>无法确认当前控制状态。暂停新增，原指令仍需核实。</span>
            <button type="button" className="risk-link" onClick={retry}>
              重新查询控制状态
            </button>
          </div>
        )}
        {phase === "UNKNOWN" && control.commandId && !busy && (
          <div className="control-alert" role="alert">
            <span>
              停发指令 {control.commandId} 结果未知，发出后 60
              秒内仍可能生效，请按尚未停发处理。可查询、重发或重新急停。
            </span>
            <button type="button" className="risk-link" onClick={() => stop(control.commandId)}>
              以原编号重发
            </button>
            <button type="button" className="risk-link" onClick={() => stop()}>
              重新急停
            </button>
          </div>
        )}
        {!initial && control.commandId && (
          <details className="sender-list">
            <summary>停发范围与执行端回执</summary>
            <p>全部普通与强制新发　·　指令 {control.commandId}</p>
            <ul>
              {[...new Map(control.nodes.map((node) => [node.id, node])).values()].map((node) => (
                <li key={node.id}>
                  <b>{node.id}</b>
                  <span>{nodeText[node.state]}</span>
                  <span>{node.at || "未收到时间"}</span>
                </li>
              ))}
            </ul>
          </details>
        )}
      </aside>
      {canReadRisk && risk ? (
        <Risk positions={positions} blocked={blocked} />
      ) : children ? (
        children(blocked)
      ) : (
        <Dealer inquiries={inquiries} blocked={blocked} />
      )}
    </>
  );
}

function Risk({ positions, blocked }: { positions: RiskGateway; blocked: boolean }) {
  const [data, setData] = useState<{ snapshot: RiskSnapshot; clock: Clock }>();
  const [message, report] = useState("");
  const current = useRef<AbortController | null>(null);
  const revision = useRef(0n);
  const seconds = useCountdown(data?.clock);
  const refresh = useCallback(async () => {
    current.current?.abort();
    const request = new AbortController();
    current.current = request;
    const sent = clockStart();
    try {
      const snapshot = await positions(request.signal);
      if (request.signal.aborted) return;
      if (BigInt(snapshot.revision) <= revision.current) {
        report("返回的版本较旧，仍显示最后可信快照。");
        return;
      }
      revision.current = BigInt(snapshot.revision);
      setData({
        snapshot,
        clock: calibrate(sent, snapshot),
      });
      report("");
    } catch {
      if (!request.signal.aborted) report("暂时无法读取最新持仓，请稍后刷新。");
    }
  }, [positions]);
  useEffect(() => {
    refresh();
    return () => current.current?.abort();
  }, [refresh]);
  return (
    <main className="terminal risk-view">
      <div className="trade-title">
        <div>
          <p className="eyebrow">交易员　/　只读风险视图</p>
          <h1>持仓与敞口</h1>
        </div>
        <button type="button" className="secondary" onClick={refresh}>
          刷新快照
        </button>
      </div>
      {message && (
        <p className="warning" role="status">
          {message}
        </p>
      )}
      {data && (
        <Exposure
          snapshot={data.snapshot}
          stale={!isLive(seconds) || !!message}
          blocked={blocked}
        />
      )}
    </main>
  );
}
