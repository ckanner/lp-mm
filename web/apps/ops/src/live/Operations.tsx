import { sections } from "@lpmm/operations/configuration";
import type { Access } from "@lpmm/session/identity";
import { useEffect, useMemo, useRef, useState } from "react";
import { destination, menu, type Place, tools, type View } from "./navigation";
import { Workbench } from "./Workbench";
import "@lpmm/operations/cash.css";
import { type Command, type Outcome, transactions } from "./transactions";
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
  const service = useMemo(() => transactions(access), [access]);
  const routes = useMemo(() => menu(access), [access]);
  const [selection, select] = useState<View>();
  const active = selection?.place ?? routes[0];
  function visit(place: Place, target = "") {
    update(undefined);
    select({ place, target });
  }
  const [result, update] = useState(() => restore(service));
  const [busy, report] = useState(false);
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);
  async function run(command?: Command) {
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    report(true);
    try {
      const outcome = await (command
        ? service.submit(command)
        : service.inspect(controller.signal));
      if (controller.signal.aborted) return;
      select(destination(routes, outcome.pointer, command));
      update(outcome);
    } catch {
      update("damaged");
    } finally {
      request.current = null;
      report(false);
    }
  }
  if (busy)
    return (
      <main className="ops-width ops-main">
        <p role="status">正在核查操作回执…</p>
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
  if (result?.kind === "unknown")
    return (
      <main className="ops-width ops-main">
        <h1>操作结果待核实</h1>
        <p>请查询原操作。确认前不能再次提交，也不能手工解除资金占用。</p>
        <div className="ops-progress" role="status">
          <strong>原操作号　{result.pointer.operationId}</strong>
          <button className="ops-secondary" type="button" onClick={() => run()}>
            查询原操作
          </button>
        </div>
      </main>
    );
  if (!active)
    return (
      <main className="ops-width ops-main">
        <h1>暂无可用的运营模块</h1>
        <p>请联系管理员核对当前账户的读取权限。</p>
      </main>
    );
  const { section } = active;
  const modules = routes.filter(
    (place, index) => routes.findIndex((tab) => tab.section === place.section) === index,
  );
  const tabs = routes.filter((place) => place.section === section);
  const target = selection?.target ?? "";
  return (
    <>
      <nav className="ops-nav" aria-label="运营模块">
        <div className="ops-width">
          {modules.map((place) => (
            <button
              type="button"
              key={place.section}
              aria-current={section === place.section ? "page" : undefined}
              onClick={() => visit(place)}
            >
              {sections[place.section]}
            </button>
          ))}
        </div>
      </nav>
      <main className="ops-width ops-main">
        <div className="ops-heading ops-title">
          <div>
            <p>运营中心　/　{access.profile.organization}</p>
            <h1>{sections[section]}</h1>
          </div>
          <p>
            {access.profile.role === "operator" ? "按授权范围复核" : "内部只读"}
            <br />
            授权版本 {access.profile.authorizationVersion}
          </p>
        </div>
        {result && (
          <p role="status" className="ops-notice" data-warn={result.kind === "rejected"}>
            {result.message}　操作号 {result.pointer.operationId}
          </p>
        )}
        {tabs.length > 1 && (
          <nav className="ops-tabs" aria-label="模块功能">
            {tabs.map((tab) => (
              <button
                type="button"
                key={tab.tool}
                aria-pressed={tab === active}
                onClick={() => visit(tab)}
              >
                {tools[tab.tool]}
              </button>
            ))}
          </nav>
        )}
        <Workbench
          key={JSON.stringify([section, active.tool, target])}
          active={active}
          desk={{
            access,
            target,
            submit: run,
            open: (tool, id) => {
              const next = routes.find((tab) => tab.tool === tool);
              select(next && { place: next, target: id ?? "" });
              update(undefined);
            },
          }}
        />
      </main>
    </>
  );
}
