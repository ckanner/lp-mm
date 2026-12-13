import { label } from "@lpmm/contracts/movements";
import * as wire from "@lpmm/contracts/operations";
import { purposes } from "@lpmm/operations/ledger";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { correctionPermission } from "./bookActions";
import { distinct, exact, Items, money } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, Queue } from "./Remote";

type Ledger = ReturnType<typeof wire.cashPage>;
type Event = Ledger["sources"][number];
type Journal = Ledger["journal"][number];

export function verifyLedger(ledger: Ledger, entity: string) {
  distinct(ledger.sources.map((row) => row.id));
  distinct(ledger.journal.map((row) => row.id));
  wire.requireShape(
    ledger.journal.every((line) => ledger.sources.some((row) => row.id === line.source)),
  );
  for (const row of ledger.sources) {
    wire.requireShape(
      row.entity === entity && (row.direction === "OUT") === (row.purpose === "DELIVERY"),
    );
    wire.requireShape(label(row.proof) && label(row.correction));
    const amount = exact(row.amount, row.scale);
    const lines = ledger.journal.filter((line) => line.source === row.id);
    const original = lines.find((line) => !line.reverses);
    wire.requireShape((original?.id ?? "") === row.related);
    wire.requireShape(lines.length <= 2);
    for (const line of lines) {
      wire.requireShape(label(line.reason));
      wire.requireShape(!!line.debit.trim() && !!line.credit.trim());
      wire.requireShape(row.asset === line.asset && exact(line.amount, row.scale) === amount);
      if (line.reverses) {
        wire.requireShape(!!original);
        wire.requireShape(line.reverses === row.related && line.proof === row.correction);
        wire.requireShape(line.debit === original.credit && line.credit === original.debit);
      } else {
        wire.requireShape(row.related === line.id && line.proof === row.proof);
        wire.requireShape((row.direction === "IN" ? line.debit : line.credit) === row.account);
      }
    }
  }
}
export function Cash({ desk }: { desk: Desk }) {
  const { at } = useBusinessTime();
  return (
    <Queue
      path="/cash-events"
      access={desk.access}
      filter={{}}
      decode={wire.cashPage}
      mark={(data) => ({
        snapshot: JSON.stringify([data.revision, data.asOf]),
        ids: data.sources.map((row) => row.id),
      })}
      check={(data) => verifyLedger(data, desk.access.profile.organization)}
    >
      {(data) => (
        <>
          <p className="ops-muted live-stamp">
            已核实收付　·　{at(data.asOf)}　·　版本 {data.revision}
          </p>
          <Items
            initial={desk.target}
            title="外部流水"
            rows={data.sources}
            summary={(row) => (
              <>
                <span>
                  <b>{row.party}</b>
                  <small>{row.id}</small>
                </span>
                <span>
                  {purposes[row.purpose]}
                  <strong>{money(row.amount, row.asset)}</strong>
                </span>
              </>
            )}
          >
            {(row) => (
              <Item
                row={row}
                entries={data.journal.filter((line) => line.source === row.id)}
                desk={desk}
              />
            )}
          </Items>
        </>
      )}
    </Queue>
  );
}
function Item({ desk, row, entries }: { desk: Desk; row: Event; entries: readonly Journal[] }) {
  const { at } = useBusinessTime();
  const [proof, type] = useState("");
  const reversal = entries.find((line) => !!line.reverses);
  const journal = entries.find((line) => !line.reverses);
  const complete = money(row.amount, row.asset);
  const canCorrect = journal && !reversal && row.correction && correctionPermission(desk.access);
  return (
    <>
      <div className="ops-heading">
        <h2>
          {row.party}　·　{purposes[row.purpose]}
        </h2>
        <span>{row.id}</span>
      </div>
      <p className="ops-value">
        <span>{row.direction === "IN" ? "已收款" : "已交付"}</span>
        <strong>{complete}</strong>
      </p>
      <Facts
        values={[
          ["归属法人", row.entity],
          ["账户", row.account],
          ["对账单 / 明细", `${row.statement} / ${row.line}`],
          ["外部凭据", row.proof],
          ["发生时间", at(row.at)],
        ]}
      />
      {entries.map((line) => (
        <details key={line.id} className="live-record">
          <summary>
            {line.reverses ? "反向凭证" : "登记凭证"}　{line.id}
          </summary>
          <Facts
            values={[
              ["借方", line.debit],
              ["贷方", line.credit],
              ["金额", money(line.amount, line.asset)],
              ["证据", line.proof],
              ["原凭证", line.reverses || "—"],
              ["操作号", line.operationId],
              ["操作人", line.actor],
              ["操作原因", line.reason],
              ["记账时间", at(line.at)],
            ]}
          />
        </details>
      ))}
      <p className="ops-muted">
        只登记已核实的事实，不会发起资金划转。
        {reversal
          ? "原记录已冲正，相关交收需重新核查。"
          : journal
            ? "同一外部流水只能登记一次。"
            : "本笔尚未登记。"}
      </p>
      {canCorrect && (
        <Confirm
          title="冲正"
          checkReason={label}
          canSubmit={label(proof) && proof === row.correction}
          facts={[
            ["原凭证", journal.id],
            ["客户机构", row.party],
            ["原借方", journal.debit],
            ["原贷方", journal.credit],
            ["原金额", complete],
            ["冲正借方", journal.credit],
            ["冲正贷方", journal.debit],
            ["冲正依据", row.correction],
          ]}
          commit={(reason, operationId) =>
            desk.submit(
              {
                kind: "reverse",
                sourceId: row.id,
                purpose: row.purpose,
                original: journal,
                input: { reason, journalId: journal.id, expectedVersion: journal.version, proof },
              },
              operationId,
            )
          }
        >
          <p className="ops-notice" data-warn="true">
            此操作追加一笔反向凭证，保留原记录。已核实冲回证据　{row.correction}
          </p>
          <label>
            核对冲回凭据编号
            <input
              autoComplete="off"
              maxLength={128}
              value={proof}
              onChange={(e) => type(e.currentTarget.value)}
            />
          </label>
        </Confirm>
      )}
    </>
  );
}
