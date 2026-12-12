import { type Section, sections } from "@lpmm/operations/configuration";
import type { Access } from "@lpmm/session/identity";
import type { Pointer } from "@lpmm/session/pending";
import type { Context } from "./Remote";
import { authorized, type Command, managed } from "./transactions";

export const tools = {
  catalogue: "配置目录",
  users: "客户用户",
  capacity: "交易能力",
  settlement: "履约核销",
  watch: "风险监控",
  trace: "订单穿透",
  review: "外单核查",
  cash: "资金登记与冲正",
  differences: "对账差异",
};
export type Tool = keyof typeof tools;
export type Place = { section: Section; tool: Tool };
export type Desk = Context & { target: string; open: (tool: Tool, target?: string) => void };
export type View = { place: Place; target: string };
export function menu(access: Access) {
  const routes: Place[] = [];
  if (authorized(access, "CONFIG_READ"))
    for (const section of Object.keys(sections) as Section[])
      if (section !== "positions" || authorized(access, "RISK_READ"))
        routes.push({ section, tool: "catalogue" });
  if (managed(access).length) routes.push({ section: "parties", tool: "users" });
  if (authorized(access, "SETTLEMENT_READ"))
    routes.push(
      { section: "parties", tool: "capacity" },
      { section: "parties", tool: "settlement" },
    );
  if (authorized(access, "RISK_READ"))
    routes.push({ section: "risk", tool: "watch" }, { section: "positions", tool: "trace" });
  if (authorized(access, "EXTERNAL_READ")) routes.push({ section: "positions", tool: "review" });
  if (authorized(access, "CASH_READ")) routes.push({ section: "positions", tool: "cash" });
  if (authorized(access, "RECON_READ")) routes.push({ section: "positions", tool: "differences" });
  return routes;
}
export function destination(routes: Place[], pointer: Pointer, command?: Command) {
  const page = pointer.page;
  const place = routes.find((item) =>
    item.tool === "catalogue" ? item.section === page : item.tool === page,
  );
  if (!place) return;
  let target = "";
  if (command?.kind === "user") target = command.input.party;
  if (command?.kind === "allocate") target = command.input.obligationId;
  if (command?.kind === "review") target = command.externalId;
  if (command?.kind === "follow") target = command.batch;
  if (command?.kind === "record") target = command.input.eventId;
  return { place, target };
}
