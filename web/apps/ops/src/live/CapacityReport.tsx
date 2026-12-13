import { capacity, requireShape } from "@lpmm/contracts/operations";
import { CapacityView } from "@lpmm/operations/SettlementPanel";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { bookAccess, numbered } from "./books";
import { distinct, exact, money } from "./Items";
import type { Desk } from "./navigation";
import { type PageMark, Queue } from "./Remote";

function decode(value: unknown) {
  const report = capacity(value);
  const deposit = report.capacity.deposit;
  return { report, items: deposit?.items ?? [], nextCursor: deposit?.nextCursor ?? "" };
}
type Page = ReturnType<typeof decode>;

function verify({ report, items, nextCursor }: Page, id: string, allowed: boolean) {
  const d = report.capacity.deposit;
  requireShape(
    report.party === id &&
      !!d === (report.mode === "DEPOSIT" && report.capacity.status !== "MISSING"),
  );
  if (!d) return;
  if (d.verified !== null && d.withdrawal !== null && d.offset !== null) {
    requireShape(
      exact(d.verified, 18) ===
        exact(d.principal, 18) + exact(d.withdrawal, 18) + exact(d.offset, 18),
    );
    if (d.count === "0") requireShape(exact(d.verified, 18) === 0n);
  }
  const visible = allowed && d.count !== "0";
  requireShape(visible === (d.items !== undefined));
  if (visible) requireShape(items.length > 0 && items.length <= 100);
  if (d.nextCursor !== undefined)
    requireShape(visible && nextCursor.length > 0 && nextCursor.length <= 512);
  requireShape(d.proof === (visible && d.count === "1" ? items[0]?.journal : ""));
  distinct(items.map((x) => x.journal));
  for (const lot of items) {
    requireShape(numbered(lot.journal, /^J-[1-9]\d{0,18}$/));
    requireShape(exact(lot.amount, 18) >= exact(lot.frozen, 18) + exact(lot.paid, 18));
  }
}
function mark({ report, items, nextCursor }: Page, history: readonly PageMark[]) {
  const { deposit, ...metrics } = report.capacity;
  const ids = items.map((x) => x.journal);
  if (deposit && ids.length) {
    const seen = BigInt(history.reduce((total, p) => total + p.ids.length, ids.length));
    const count = BigInt(deposit.count);
    requireShape(nextCursor ? seen < count : seen === count);
  }
  return {
    ids,
    snapshot: JSON.stringify([
      report.party,
      report.policyVersion,
      report.cashVersion,
      report.asset,
      report.asOf,
      report.mode,
      metrics,
      deposit && [
        deposit.count,
        deposit.multiple,
        deposit.verified,
        deposit.principal,
        deposit.withdrawal,
        deposit.offset,
      ],
    ]),
  };
}
export function CapacityReport({ desk, id }: { desk: Desk; id: string }) {
  const { at } = useBusinessTime();
  const grants = desk.access.profile.grants;
  const allowed = grants.includes("CASH_READ") && grants.includes("OPS_ALL_ACCOUNTS");
  return (
    <Queue
      path={`/counterparties/${id}/capacity`}
      access={desk.access}
      filter={{}}
      pagerLabel="预存"
      decode={decode}
      mark={mark}
      check={(page) => verify(page, id, allowed)}
    >
      {({ report: item, items }) => {
        const { deposit, ...metrics } = item.capacity;
        return (
          <section className="ops-detail">
            <div className="ops-heading">
              <h2>
                {item.party} · {item.mode === "CREDIT" ? "授信" : "预存"}
              </h2>
              <span>
                策略 {item.policyVersion}　/　资金 {item.cashVersion}
              </span>
            </div>
            <p className="ops-muted">快照　{at(item.asOf)}</p>
            <CapacityView asset={item.asset} data={deposit ? { ...metrics, deposit } : metrics} />
            {deposit && (
              <>
                <h3>预存入账明细</h3>
                <p className="ops-muted">
                  上方按 {item.asset}{" "}
                  逐笔折算并计入折扣，合计覆盖所有页。以下为原币金额，已冲正的入账不计入。
                </p>
                {deposit.count === "0" ? (
                  <p>暂无未冲正的预存入账。</p>
                ) : (
                  !allowed && <p>查看原币明细需收付读取权限及全部账户范围。</p>
                )}
                {items.map((lot) => (
                  <article key={lot.journal} className="live-note">
                    <h4>入账凭证　{lot.journal}</h4>
                    <Facts
                      values={[
                        ["原币入账", money(lot.amount, lot.asset)],
                        ["提款冻结", money(lot.frozen, lot.asset)],
                        ["已抵付", money(lot.paid, lot.asset)],
                      ]}
                    />
                    {bookAccess(desk.access, "JOURNAL_READ") && (
                      <button
                        type="button"
                        className="ops-secondary"
                        onClick={() =>
                          desk.open("journals", lot.journal, {
                            via: "capacity",
                            label: item.party,
                            returnTarget: item.party,
                          })
                        }
                      >
                        查看凭证 {lot.journal}
                      </button>
                    )}
                  </article>
                ))}
              </>
            )}
            <p className="ops-muted">策略调整仅影响后续新增，既有履约按原始占用核查。</p>
          </section>
        );
      }}
    </Queue>
  );
}
