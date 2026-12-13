import * as wire from "@lpmm/contracts/operations";
import {
  allowed,
  hasAllocatableAmount,
  hasExactRemainder,
  inputScale,
} from "@lpmm/operations/settlement";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { type ReactNode, useState } from "react";
import { CapacityReport } from "./CapacityReport";
import { distinct, exact, Items, money, ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, Lookup, type PageMark, Queue, Remote } from "./Remote";
import { instant } from "./selectionFacts";
import { allocationPurpose, authorized, reviewReasons, writable } from "./transactions";

type Terms = ReturnType<typeof wire.obligation>;
type Source = Terms["sources"][number];
type Policy = ReturnType<typeof wire.capacity>;
const status = {
  RECEIVABLE: "待收款",
  PARTIAL: "部分已收",
  DELIVERY: "待交付",
  DELIVERING: "部分已交付",
  CLOSED: "已结清",
  REVIEW: "待复核",
};
function Party({
  desk,
  id,
  children,
}: {
  desk: Desk;
  id: string;
  children: (policy: Policy) => ReactNode;
}) {
  return (
    <Remote
      path={`/counterparties/${id}/capacity`}
      access={desk.access}
      decode={wire.capacity}
      check={(row) => wire.requireShape(row.party === id)}
    >
      {children}
    </Remote>
  );
}
export function Capacity({ desk }: { desk: Desk }) {
  return (
    <Lookup label="机构编号" initial={desk.target}>
      {(id) => <CapacityReport desk={desk} id={id} />}
    </Lookup>
  );
}
const fundingLimit = 30;
export function verifyTerms(order: Terms, id: string) {
  wire.requireShape(order.id === id);
  for (const side of [order.incoming, order.outgoing]) {
    const open = exact(side.open, side.scale);
    wire.requireShape(exact(side.requested, side.scale) === exact(side.settled, side.scale) + open);
    if (order.state === "CLOSED") wire.requireShape(open === 0n);
  }
  distinct(order.sources.map((item) => item.id));
  // A historical display ID can repeat across actors. Each assignment has
  // its own journal, unique within the authenticated entity.
  distinct(order.allocations.map((item) => item.journal));
  const sources = new Map(order.sources.map((row) => [row.id, row]));
  const allocated = new Set<string>();
  for (const item of order.allocations) {
    const source = sources.get(item.source);
    wire.requireShape(source !== undefined);
    wire.requireShape(exact(item.amount, source.scale) <= exact(source.amount, source.scale));
    allocated.add(item.source);
  }
  wire.requireShape(order.allocations.length + sources.size - allocated.size <= fundingLimit);
  for (const row of order.sources) {
    const side = row.direction === "IN" ? order.incoming : order.outgoing;
    const remaining = exact(row.remaining, row.scale),
      maximum = exact(row.maximum, row.scale);
    wire.requireShape(remaining <= exact(row.amount, row.scale) && maximum <= remaining);
    if (maximum)
      wire.requireShape(row.asset === side.asset && exact(row.maximum, 18) <= exact(side.open, 18));
    if (hasExactRemainder(row))
      wire.requireShape(maximum === remaining || row.maximum === side.open);
  }
}
function markTerms(row: Terms, history: readonly PageMark<string>[]): PageMark<string> {
  const groups = new Map<string, string>();
  for (const source of row.sources) {
    // A receipt may span pages. Compare its financial identity in memory only.
    const signature = JSON.stringify([
      source.account,
      source.journal,
      source.direction,
      source.purpose,
      source.asset,
      source.scale,
      source.amount,
      source.maximum,
      source.remaining,
    ]);
    for (const page of history) {
      const prior = page.groups?.get(source.id);
      wire.requireShape(prior === undefined || prior === signature);
    }
    groups.set(source.id, signature);
  }
  return {
    snapshot: JSON.stringify([
      row.id,
      row.party,
      row.asOf,
      row.version,
      row.policyVersion,
      row.cashVersion,
      row.state,
      row.dueAt,
      row.reviewReason,
    ]),
    ids: row.allocations.map((item) => item.journal),
    groups,
  };
}
export function Settlement({ desk }: { desk: Desk }) {
  return (
    <Lookup label="履约单号" initial={desk.target}>
      {(id) => (
        <Queue
          path={`/obligations/${id}`}
          access={desk.access}
          filter={{}}
          limit={fundingLimit}
          decode={wire.obligation}
          mark={markTerms}
          check={(row) => verifyTerms(row, id)}
        >
          {(order) => (
            <Party id={order.party} desk={desk}>
              {(policy) => <Book order={order} policy={policy} desk={desk} />}
            </Party>
          )}
        </Queue>
      )}
    </Lookup>
  );
}
function Book({ desk, order, policy }: { desk: Desk; order: Terms; policy: Policy }) {
  const { at } = useBusinessTime();
  const incoming = order.incoming,
    outgoing = order.outgoing;
  const aligned =
    order.policyVersion === policy.policyVersion && order.cashVersion === policy.cashVersion;
  const canAllocate =
    aligned &&
    order.state !== "CLOSED" &&
    writable(desk.access, "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE");
  return (
    <>
      <section className="ops-detail live-book">
        <div className="ops-heading">
          <h2>
            {order.party}　·　{order.id}
          </h2>
          <span>
            {status[order.state]}　/　版本 {order.version}
          </span>
        </div>
        <p className="ops-muted">
          履约快照　{at(order.asOf)}　·　策略 {order.policyVersion}　/　资金 {order.cashVersion}
        </p>
        <ReadTime label="客户能力快照" asOf={policy.asOf} />
        <Facts
          values={[
            ["履约截止", instant(at, order.dueAt)],
            ...(order.reviewReason
              ? [["复核原因", reviewReasons[order.reviewReason]] as const]
              : []),
            ["原始占用编号", order.usageId],
            ["原始占用", aligned ? money(order.reserve, policy.asset) : "待核对计量币种"],
            [
              "应收 / 已收",
              `${money(incoming.requested, incoming.asset)} / ${money(incoming.settled, incoming.asset)}`,
            ],
            ["尚未收取", money(incoming.open, incoming.asset)],
            [
              "应交 / 已交",
              `${money(outgoing.requested, outgoing.asset)} / ${money(outgoing.settled, outgoing.asset)}`,
            ],
            ["尚未交付", money(outgoing.open, outgoing.asset)],
          ]}
        />
        <p className="ops-notice" data-warn={!aligned || order.state !== "CLOSED"}>
          {!aligned
            ? "资金或策略版本已变化，请重新查询履约单。"
            : order.state === "CLOSED"
              ? "收付两侧均已完成，请按凭证核对释放记录。"
              : order.state === "REVIEW"
                ? "当前需人工复核，保留原始占用。仅可补核销已核实的收付款。两侧核销完毕仍须独立复核，请勿重复交付。"
                : "两侧均完成前保留原始占用，单侧完成不释放。"}
        </p>
        <div className="ops-actions">
          <button
            type="button"
            className="ops-secondary"
            onClick={() => desk.open("capacity", order.party)}
          >
            查看机构交易能力
          </button>
        </div>
      </section>
      <p className="ops-muted">
        仅显示本页核销记录，同一凭据的记录可能跨页。应收、应付及未分配金额请勿跨页相加。
      </p>
      <Items
        title="收付凭证"
        rows={order.sources}
        summary={(row) => (
          <>
            <span>
              <b>{row.id}</b>
              <small>{allocationPurpose[row.purpose]}</small>
            </span>
            <span>
              可核销<strong>{money(row.maximum, row.asset)}</strong>
            </span>
          </>
        )}
      >
        {(row) => <Allocate row={row} order={order} desk={desk} permitted={canAllocate} />}
      </Items>
    </>
  );
}
function Allocate({
  desk,
  row,
  order,
  permitted,
}: {
  desk: Desk;
  row: Source;
  order: Terms;
  permitted: boolean;
}) {
  const [typed, edit] = useState("");
  const [useLimit, choose] = useState(false);
  const precise = hasExactRemainder(row);
  const full = precise && useLimit;
  const deposit = row.purpose === "DEPOSIT";
  const hasPermission = !deposit || authorized(desk.access, "DEPOSIT_ALLOCATE");
  const value = full ? row.maximum : typed;
  return (
    <>
      <div className="ops-heading">
        <h2>{row.id}</h2>
        <span>{row.asset}</span>
      </div>
      <Facts
        values={[
          ["核销用途", allocationPurpose[row.purpose]],
          ["来源账户别名", row.account],
          ["凭据", row.proof],
          ["入账凭证", row.journal || "尚未登记"],
          ["原金额", money(row.amount, row.asset)],
          ["未分配", money(row.remaining, row.asset)],
          ["冲回凭证", row.correction || "—"],
        ]}
      />
      {deposit && (
        <p className="ops-notice" data-warn="true">
          预存抵付会扣减预存本金，可能降低交易额度。不会新增入账。
          {!hasPermission && "当前无预存抵付权限。"}
        </p>
      )}
      {order.allocations
        .filter((item) => item.source === row.id)
        .map((entry) => (
          <div className="live-note" key={entry.journal}>
            <b>已核销 {money(entry.amount, row.asset)}</b>
            <p>
              {entry.journal}　·　操作号 {entry.operationId}
            </p>
          </div>
        ))}
      {permitted && hasPermission && hasAllocatableAmount(row) ? (
        <Confirm
          title="核销"
          canSubmit={full || allowed(row, value)}
          facts={[
            ["客户机构", order.party],
            ["履约单", order.id],
            ["来源流水", row.id],
            ["来源账户", row.account],
            ["核销方向", allocationPurpose[row.purpose]],
            ...(deposit ? [["本金影响", "按抵付额扣减预存本金，可能降低交易额度。"] as const] : []),
            ["原始占用", order.usageId],
            ["凭证", row.journal],
            ["核销方式", full ? "沿用原额" : "手动输入"],
            ["分配额", money(value, row.asset)],
            ...(order.reviewReason
              ? [
                  ["复核原因", reviewReasons[order.reviewReason]] as const,
                  ["处理结果", "仅补核销，保留占用。不发起交付，也不解除复核。"] as const,
                ]
              : []),
            ["履约版本", order.version],
            ["资金版本", order.cashVersion],
            ["策略版本", order.policyVersion],
          ]}
          commit={(reason, operationId) =>
            desk.submit(
              {
                kind: "allocate",
                sourceAccount: row.account,
                asset: row.asset,
                party: order.party,
                purpose: row.purpose,
                input: {
                  reason,
                  source: row.id,
                  journal: row.journal,
                  obligationId: order.id,
                  amount: value,
                  expectedVersion: order.version,
                  cashVersion: order.cashVersion,
                  policyVersion: order.policyVersion,
                },
              },
              operationId,
            )
          }
        >
          <label>
            本次核销金额 · {row.asset}
            <input
              type="text"
              inputMode="decimal"
              autoComplete="off"
              value={value}
              maxLength={39}
              readOnly={full}
              onChange={(event) => edit(event.currentTarget.value)}
            />
          </label>
          {precise && (
            <>
              <p className="ops-muted">
                原单未结额或来源余额含更细的尾款。使用原额可精确核销，不能拆分尾款或舍入。
              </p>
              <button
                type="button"
                className="ops-secondary"
                onClick={() => {
                  edit("");
                  choose(!full);
                }}
              >
                {full ? "改为手动输入" : `使用原额 ${money(row.maximum, row.asset)}`}
              </button>
            </>
          )}
          <p className="ops-muted">
            手动输入须大于零，不超过 {money(row.maximum, row.asset)}，最多 {inputScale(row)}{" "}
            位小数。核销只分配已登记事实。
          </p>
        </Confirm>
      ) : (
        <p className="ops-muted">此笔暂不可分配。</p>
      )}
    </>
  );
}
