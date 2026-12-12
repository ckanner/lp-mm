import * as wire from "@lpmm/contracts/operations";
import { businessTime, useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { distinct, Items, money, validProof } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, Queue, Remote } from "./Remote";
import { writable } from "./transactions";

type Batch = ReturnType<typeof wire.batch>;
type Finding = Batch["findings"][number];
const descriptions = { MATCH: "相符", ALERT: "存在差异", EMPTY: "未取得可比数据" };
export function checkBatch(row: Batch, id: string, entity: string) {
  wire.requireShape(
    row.id === id && row.entity === entity && row.findingCount === String(row.findings.length),
  );
  wire.requireShape(row.findings.every((item) => item.batch === id));
  distinct(row.findings.map((item) => item.id));
  distinct(row.checks.map((check) => check.code));
}
export function Reconciliation({ desk }: { desk: Desk }) {
  const entity = desk.access.profile.organization;
  return (
    <Queue
      path="/reconciliations"
      access={desk.access}
      filter={{}}
      decode={wire.batches}
      check={(page) => {
        wire.requireShape(page.items.every((item) => item.entity === entity));
        distinct(page.items.map((item) => item.id));
      }}
    >
      {(page) => (
        <Items
          title="对账批次"
          rows={page.items}
          initial={desk.target}
          summary={(row) => (
            <>
              <span>
                <b>{row.id}</b>
                <small>{row.owner}</small>
              </span>
              <span>
                {businessTime(row.zone).at(row.asOf).slice(0, 10)}
                <strong>{row.findingCount} 项差异</strong>
              </span>
            </>
          )}
        >
          {(row) => (
            <Remote
              access={desk.access}
              path={`/reconciliations/${row.id}`}
              decode={wire.batch}
              check={(data) => {
                checkBatch(data, row.id, entity);
                wire.requireShape(data.zone === row.zone && data.asOf === row.asOf);
              }}
            >
              {(data) => (
                <>
                  <div className="ops-heading">
                    <h2>
                      {data.id}　·　{data.entity}
                    </h2>
                    <span>
                      {data.zone}　{data.owner}
                    </span>
                  </div>
                  <p className="ops-muted">证据截止　{businessTime(data.zone).at(data.asOf)}</p>
                  <div className="live-checks">
                    {data.checks.map((item) => (
                      <div key={item.code}>
                        <strong>{item.code}</strong>
                        <span data-alert={item.state !== "MATCH"}>
                          {descriptions[item.state]} · {item.count} 项
                        </span>
                      </div>
                    ))}
                  </div>
                  <details className="live-record">
                    <summary>原始证据游标 · {data.cursors.length} 项</summary>
                    {data.cursors.map((item) => (
                      <p key={JSON.stringify(item)}>
                        {item.venue} / {item.account}　{item.cursor}
                      </p>
                    ))}
                  </details>
                  {data.findings.length === 0 ? (
                    <p>本批次没有已记录的差异。</p>
                  ) : (
                    data.findings.map((item) => (
                      <Difference key={item.id} item={item} desk={desk} />
                    ))
                  )}
                </>
              )}
            </Remote>
          )}
        </Items>
      )}
    </Queue>
  );
}
function Difference({ item, desk }: { item: Finding; desk: Desk }) {
  const { at } = useBusinessTime();
  const [proof, edit] = useState("");
  return (
    <details className="live-record">
      <summary>
        {item.id}　·　{item.code}　·　{item.state === "OPEN" ? "待跟进" : "待新批次复验"}
      </summary>
      <Facts
        values={[
          ["责任人", item.owner],
          ["来源", item.source],
          ["关联编号", item.reference || "未知"],
          ["预期", item.expected || "未知"],
          ["实测", item.observed || "未知"],
          ["差额", item.difference === null ? "未知" : money(item.difference, item.asset)],
          ["差异原因", item.reason],
          ["当前版本", item.version],
        ]}
      />
      {item.notes.map((note) => (
        <div key={note.operationId} className="live-note">
          <b>
            {note.actor}　·　{at(note.at)}
          </b>
          <p>{note.reason}</p>
          <p>
            证据 {note.proof}　/　操作号 {note.operationId}
          </p>
        </div>
      ))}
      {writable(desk.access, "RECON_READ", "RECON_FOLLOWUP") && (
        <Confirm
          title="跟进"
          canSubmit={validProof(proof)}
          facts={[
            ["原批次", item.batch],
            ["差异编号", item.id],
            ["当前版本", item.version],
            ["补充凭据", proof],
          ]}
          commit={(reason, operationId) =>
            desk.submit(
              {
                kind: "follow",
                batch: item.batch,
                input: { reason, findingId: item.id, expectedVersion: item.version, proof },
              },
              operationId,
            )
          }
        >
          <p className="ops-muted">跟进只追加说明和证据引用，原差异由后续独立批次复验。</p>
          <label>
            补充凭据编号
            <input
              type="text"
              maxLength={128}
              autoComplete="off"
              value={proof}
              onChange={(event) => edit(event.currentTarget.value)}
            />
          </label>
        </Confirm>
      )}
    </details>
  );
}
