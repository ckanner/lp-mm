import type { Access } from "@lpmm/session/identity";
import { BusinessTime } from "@lpmm/ui/BusinessTime";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { BankResult, watchPrivacy } from "./BankResult";
import { downloadOnce } from "./bookActions";
import { useCalendar } from "./business";
import { Emergency } from "./Emergency";
import { checked, type Payment } from "./movements";
import {
  destination,
  groups,
  menu,
  navigation,
  type Origin,
  openTool,
  type Place,
  pageId,
  pages,
  type View,
} from "./navigation";
import { PendingWrite } from "./Remote";
import { Archive } from "./ReviewDetails";
import { Workbench } from "./Workbench";
import { givenUp, walletPage } from "./walletWrites";
import "@lpmm/operations/cash.css";
import { type Command, canInspect, type Outcome, transactions } from "./transactions";
import "@lpmm/operations/operations.css";
import "./operations.css";

function restore(service: ReturnType<typeof transactions>): Outcome | "damaged" | undefined {
  try {
    const pointer = service.current();
    return pointer ? { kind: "unknown", pointer } : undefined;
  } catch {
    return "damaged";
  }
}
export default function Operations({ access }: { access: Access }) {
  const {
    organization,
    principal,
    role,
    account,
    authorizationVersion,
    grants,
    accounts,
    tradingLead,
  } = access.profile;
  return (
    <div className="ops-surface">
      <div
        className="ops-watermark"
        data-stamp={`${organization}  /  ${principal}`}
        aria-hidden="true"
      />
      <Emergency
        access={access}
        key={JSON.stringify([
          organization,
          principal,
          role,
          account,
          authorizationVersion,
          grants,
          accounts,
          tradingLead,
        ])}
      >
        <Workspace access={access} />
      </Emergency>
    </div>
  );
}
function Workspace({ access }: { access: Access }) {
  const [loading, progress] = useState("");
  const service = useMemo(() => transactions(access, "operations", "0", progress), [access]);
  const routes = useMemo(() => menu(access), [access]);
  const { calendar, reload } = useCalendar(access, !!routes.length);
  const [selection, select] = useState<View>();
  const [result, update] = useState(() => restore(service));
  const [busy, report] = useState(false);
  const [round, restart] = useState(0);
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);
  // Observe departures before the first request, not just after its response.
  // Returning focus never makes a previous disclosure safe to show again.
  const privacy = useRef(0);
  useLayoutEffect(
    () =>
      watchPrivacy(() => {
        privacy.current += 1;
        update((current) =>
          typeof current === "object" && "disclosure" in current ? undefined : current,
        );
      }),
    [],
  );
  async function run(command?: Command, operationId?: string, again?: "again") {
    if (request.current) return;
    const sent = command ?? service.original();
    const opened = document.hidden ? -1 : privacy.current;
    const controller = new AbortController();
    request.current = controller;
    progress("");
    report(true);
    try {
      const outcome = await (again
        ? service.resend(controller.signal)
        : command
          ? service.submit(command, operationId, controller.signal)
          : service.inspect(controller.signal));
      if (controller.signal.aborted) return;
      if (outcome.kind === "saved" && outcome.disclosure && privacy.current !== opened) {
        delete outcome.disclosure;
        delete outcome.payment;
        outcome.message = "窗口已切离，原号已隐藏。请重新核对后申请查看。";
      }
      select(
        outcome.kind === "unknown"
          ? undefined
          : destination(routes, outcome.pointer, sent, outcome.resource, outcome.pin),
      );
      if (outcome.kind === "saved" && outcome.download) {
        try {
          downloadOnce(outcome.download);
        } catch {
          outcome.message = "已核实导出记录，但未能启动下载。请核对浏览器设置。";
        }
        delete outcome.download;
      }
      update(outcome);
    } catch {
      update("damaged");
    } finally {
      if (request.current === controller) {
        request.current = null;
        report(false);
      }
    }
  }
  function giveUp(pointer: Outcome["pointer"]) {
    const target = destination(routes, pointer, service.original());
    service.abandon(pointer);
    select(target);
    // The page may be up already, and it has to read again.
    restart(round + 1);
    update({ kind: "rejected", pointer, message: givenUp });
  }
  if (busy)
    return (
      <main className="ops-width ops-main">
        <p role="status">正在核查操作回执…{loading}</p>
        {loading && (
          <button
            className="ops-secondary"
            type="button"
            onClick={() => {
              request.current?.abort();
              request.current = null;
              update(restore(service));
              select(undefined);
              report(false);
            }}
          >
            停止续读，保留原号
          </button>
        )}
      </main>
    );
  if (result === "damaged")
    return (
      <main className="ops-width ops-main">
        <p role="alert" className="ops-notice" data-warn="true">
          无法安全保留原操作号，已暂停操作。请联系管理员核查本次会话及待办记录。
        </p>
      </main>
    );
  if (result && result.kind !== "unknown" && result.disclosure) {
    const { payment } = result;
    return (
      <BankResult
        value={result.disclosure}
        close={() => update(undefined)}
        payment={payment}
        accept={() => {
          update(undefined);
          select({ ...checked(selection), payment });
        }}
      />
    );
  }
  const pending = result?.kind === "unknown";
  const active = selection?.place ?? (pending ? undefined : routes[0]);
  function visit(place: Place, target = "", origin?: Origin) {
    if (!pending) update(undefined);
    const fromRisk = active?.tool === "watch" && place.tool === "trace" && !!target;
    select({ place, target, origin, fromRisk });
  }
  return (
    <div className="ops-width ops-layout">
      {routes.length > 0 && (
        <nav className="ops-menu" aria-label="运营模块">
          {navigation(routes).map(({ label, items }) => (
            <fieldset key={label}>
              <legend>{label}</legend>
              {items.map((place) => (
                <button
                  type="button"
                  key={pageId(place)}
                  aria-current={active === place ? "page" : undefined}
                  onClick={() => visit(place)}
                >
                  {pages[pageId(place)].label}
                </button>
              ))}
            </fieldset>
          ))}
        </nav>
      )}
      <main className="ops-main">
        <header className="ops-strip">
          <span>
            {access.profile.organization}　/　
            {access.profile.role === "operator" ? "按授权范围复核" : "内部只读"}　·　授权版本{" "}
            {access.profile.authorizationVersion}
          </span>
          {typeof calendar !== "string" &&
            (calendar.snapshot ? (
              <button className="ops-sync" type="button" onClick={reload}>
                核对时区　{calendar.clock.at(calendar.snapshot.asOf)} · 版本{" "}
                {calendar.snapshot.revision}
              </button>
            ) : (
              <span>时间显示 · UTC</span>
            ))}
        </header>
        {pending && (
          <section className="ops-pending">
            <h1>操作结果待核实</h1>
            {result.note && <p>{result.note}</p>}
            {canInspect(access, result.pointer) ? (
              <>
                <p>
                  {walletPage(result.pointer.page)
                    ? "请查询原操作。本页还记得原内容时，也可以用原操作号重新提交，同一操作号只生效一次。确认前不能提交其他操作。"
                    : "请查询原操作。确认前可查阅其他页面，不能再次提交或手工解除资金占用。"}
                </p>
                <div className="ops-progress" role="status">
                  <strong>原操作号　{result.pointer.operationId}</strong>
                  <button className="ops-secondary" type="button" onClick={() => run()}>
                    查询原操作
                  </button>
                  {service.original() && (
                    <button
                      className="ops-secondary"
                      type="button"
                      onClick={() => run(undefined, undefined, "again")}
                    >
                      用原操作号重新提交
                    </button>
                  )}
                  {result.absent && (
                    <button
                      className="ops-secondary"
                      type="button"
                      onClick={() => giveUp(result.pointer)}
                    >
                      放弃这次操作
                    </button>
                  )}
                </div>
                {result.absent && (
                  <p>放弃后，本页不再保留原操作号，并重新读取申请。先前请求仍可能生效。</p>
                )}
              </>
            ) : (
              <p role="alert">原操作授权已失效，已保留待核实记录。请联系有权人员处理。</p>
            )}
          </section>
        )}
        {result && !pending && (
          <p role="status" className="ops-notice" data-warn={result.kind === "rejected"}>
            {result.message}　操作号 {result.pointer.operationId}
          </p>
        )}
        {routes.length === 0 && (
          <>
            <h1>暂无可用的运营模块</h1>
            <p>请联系管理员核对当前账户的读取权限。</p>
          </>
        )}
        {calendar === "loading" ? (
          <p role="status">正在核对法人和业务时区…</p>
        ) : calendar === "failed" ? (
          <aside className="ops-notice live-read" role="alert" data-warn="true">
            法人、时区或版本无法核实，已暂停业务页面。
            <button type="button" className="ops-secondary" onClick={reload}>
              重查业务时区
            </button>
          </aside>
        ) : (
          active && (
            <BusinessTime value={calendar.clock}>
              {result && !pending && result.review && <Archive receipt={result.review} />}
              <PendingWrite value={pending}>
                <Page
                  key={round}
                  access={access}
                  active={active}
                  submit={run}
                  target={selection?.target ?? ""}
                  fromRisk={!!selection?.fromRisk}
                  pin={selection?.pin}
                  origin={selection?.origin}
                  payment={selection?.payment}
                  routes={routes}
                  visit={visit}
                />
              </PendingWrite>
            </BusinessTime>
          )
        )}
      </main>
    </div>
  );
}

function Page({
  access,
  active,
  submit,
  target,
  fromRisk,
  pin,
  origin,
  payment,
  routes,
  visit,
}: {
  access: Access;
  active: Place;
  submit: (command: Command, id: string) => void;
  target: string;
  fromRisk: boolean;
  pin: View["pin"];
  payment: Payment | undefined;
  routes: Place[];
  origin: Origin | undefined;
  visit: (place: Place, target?: string, origin?: Origin) => void;
}) {
  const id = pageId(active);
  const info = pages[id];
  const open = openTool(routes, visit);
  return (
    <>
      <div className="ops-title ops-intro">
        <p>{groups[info.group]}</p>
        <h1>{info.label}</h1>
        <p>{info.guide}</p>
      </div>
      {info.group === "funds" && id !== "balances" && id !== "journals" && (
        <p className="ops-effect">只登记已发生的收付，提交后不会转钱。</p>
      )}
      {origin && (
        <aside className="live-read ops-notice">
          <span>
            来自{pages[origin.via].label}　{origin.label}
          </span>
          <button
            className="ops-secondary"
            type="button"
            onClick={() => open(origin.via, origin.returnTarget, origin.previous)}
          >
            返回{pages[origin.via].label}
          </button>
        </aside>
      )}
      <Workbench
        key={JSON.stringify([id, target, fromRisk, pin, origin, payment?.request.operationId])}
        active={active}
        desk={{
          access,
          target,
          fromRisk,
          pin,
          payment,
          submit,
          origin,
          open,
        }}
      />
    </>
  );
}
