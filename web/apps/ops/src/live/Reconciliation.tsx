import * as wire from "@lpmm/contracts/operations";
import { batchPattern, issuePattern } from "@lpmm/contracts/reconboard";
import { businessTime, useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useState } from "react";
import { distinct, Items, money, ReadTime, validProof } from "./Items";
import type { Desk } from "./navigation";
import { Confirm, type PageMark, Queue } from "./Remote";
import { writable } from "./transactions";

type Batch = ReturnType<typeof wire.batch>;
type Header = ReturnType<typeof wire.batches>["items"][number];
type Finding = Batch["findings"][number];
const descriptions = { MATCH: "相符", ALERT: "存在差异", EMPTY: "未取得可比数据" };
export function checkBatch(row: Batch, id: string, entity: string, partial = false) {
  wire.requireShape(
    row.id === id &&
      row.entity === entity &&
      (partial || row.findingCount === String(row.findings.length)),
  );
  wire.requireShape(
    row.findings.every(
      (item) =>
        item.batch === id && issuePattern.test(item.id) && item.id.startsWith(`D-${id.slice(2)}-`),
    ),
  );
  distinct(row.findings.map((item) => item.id));
  distinct(row.checks.map((check) => check.code));
}

// A cursor, a note or a finding without notes occupies one page slot.
function decodeDetail(value: unknown) {
  const row = wire.batch(value);
  const items = [
    ...row.cursors.map((c) => JSON.stringify([c.venue, c.account, c.cursor])),
    ...row.findings.flatMap((item) =>
      item.notes.length
        ? item.notes.map((note) => JSON.stringify([note.actor, note.operationId]))
        : [item.id],
    ),
  ];
  distinct(items);
  return { ...row, items, nextCursor: row.nextCursor ?? "" };
}
type Detail = ReturnType<typeof decodeDetail>;
type Group = { signature: string; oldest: string };
function progress(
  row: Detail,
  history: readonly PageMark<Group>[],
  finding: string,
): PageMark<Group> {
  wire.requireShape(row.nextCursor.length <= 128 && (!row.nextCursor || row.items.length > 0));
  const previous = new Map<string, Group>();
  for (const page of history) {
    wire.requireShape(page.groups !== undefined);
    for (const [id, group] of page.groups) previous.set(id, group);
  }
  const groups = new Map<string, Group>();
  for (const { id, notes, ...metadata } of row.findings) {
    const prior = previous.get(id);
    const signature = JSON.stringify(metadata);
    if (prior)
      wire.requireShape(prior.signature === signature && !!prior.oldest && notes.length > 0);
    let oldest = prior?.oldest ?? "";
    for (const note of notes) {
      wire.requireShape(!oldest || note.at <= oldest);
      oldest = note.at;
    }
    groups.set(id, { signature, oldest });
  }
  const unique = new Set([...previous.keys(), ...groups.keys()]);
  const count = BigInt(row.findingCount);
  wire.requireShape(BigInt(unique.size) <= count);
  if (finding)
    wire.requireShape(row.cursors.length === 0 && groups.size === 1 && groups.has(finding));
  else if (!row.nextCursor) wire.requireShape(BigInt(unique.size) === count);
  const { id, entity, owner, zone, asOf, checks, findingCount } = row;
  return {
    snapshot: JSON.stringify([id, entity, owner, zone, asOf, checks, findingCount]),
    ids: row.items,
    groups,
  };
}
export function Reconciliation({ desk }: { desk: Desk }) {
  const entity = desk.access.profile.organization;
  const [target, select] = useState(desk.target);
  if (target) {
    const batch = target.replace(/^D-(\d+)-\d+$/, "B-$1");
    const finding = batch === target ? "" : target;
    return (
      <>
        <div className="ops-actions">
          {finding && (
            <button type="button" className="ops-secondary" onClick={() => select(batch)}>
              查看全批
            </button>
          )}
          <button type="button" className="ops-secondary" onClick={() => select("")}>
            返回批次列表
          </button>
        </div>
        <BatchDetail key={target} desk={desk} id={batch} finding={finding} />
      </>
    );
  }
  return (
    <Queue
      path="/reconciliations"
      access={desk.access}
      filter={{}}
      decode={wire.batches}
      pagerLabel="批次列表"
      check={(page) => {
        wire.requireShape(
          page.items.every((item) => item.entity === entity && batchPattern.test(item.id)),
        );
        distinct(page.items.map((item) => item.id));
      }}
    >
      {(page) => (
        <>
          <ReadTime label="批次列表快照" asOf={page.asOf} />
          <Items
            title="对账批次"
            rows={page.items}
            summary={(row) => (
              <>
                <span>
                  <b>{row.id}</b>
                  <small>{row.owner}</small>
                </span>
                <span>
                  {businessTime(row.zone).at(row.asOf)}
                  <strong>{row.findingCount} 项差异</strong>
                </span>
              </>
            )}
          >
            {(row) => <BatchDetail desk={desk} id={row.id} row={row} finding="" />}
          </Items>
        </>
      )}
    </Queue>
  );
}

function BatchDetail({
  desk,
  id,
  row,
  finding,
}: {
  desk: Desk;
  id: string;
  row?: Header;
  finding: string;
}) {
  return (
    <Queue<Detail, Group>
      access={desk.access}
      path={`/reconciliations/${id}`}
      filter={finding ? { findingId: finding } : {}}
      decode={decodeDetail}
      conflict="批次记录已变化，请从首页重新核对。"
      check={(data) => {
        if (row)
          wire.requireShape(
            data.zone === row.zone &&
              data.asOf === row.asOf &&
              data.owner === row.owner &&
              data.findingCount === row.findingCount,
          );
      }}
      mark={(data, history) => {
        const partial = !!finding || !!data.nextCursor || history.length > 0;
        checkBatch(data, id, desk.access.profile.organization, partial);
        return progress(data, history, finding);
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
          <p className="ops-muted">
            全批 {data.findingCount} 项差异　·　
            {finding ? `仅看 ${finding}` : `本页 ${data.findings.length} 项`}
            。跟进记录按页展示，同一差异可能跨页。
          </p>
          {!finding && data.cursors.length > 0 && (
            <details className="live-record">
              <summary>原始证据游标 · {data.cursors.length} 项</summary>
              {data.cursors.map((item) => (
                <p key={JSON.stringify(item)}>
                  {item.venue} / {item.account}　{item.cursor}
                </p>
              ))}
            </details>
          )}
          {data.findingCount === "0" ? (
            <p>本批次没有已记录的差异。</p>
          ) : data.findings.length === 0 ? (
            <p>本页只含原始证据游标，请翻页查看差异。</p>
          ) : (
            data.findings.map((item) => (
              <Difference key={item.id} item={item} desk={desk} focused={!!finding} />
            ))
          )}
        </>
      )}
    </Queue>
  );
}
function Difference({ item, desk, focused }: { item: Finding; desk: Desk; focused: boolean }) {
  const { at } = useBusinessTime();
  const [proof, edit] = useState("");
  return (
    <details className="live-record" open={focused}>
      <summary>
        {item.id}　·　{item.code}　·　{item.state === "OPEN" ? "待跟进" : "待新批次复验"}
      </summary>
      <Facts
        values={[
          ["责任人", item.owner],
          ["来源", item.source],
          ["核对对象", item.asset || "未指定"],
          ["关联编号", item.reference || "未知"],
          ["预期", item.expected || "未知"],
          ["实测", item.observed || "未知"],
          [
            "差额",
            item.difference === null
              ? "未知"
              : money(item.difference, item.asset.includes("/") ? "" : item.asset),
          ],
          ["差异原因", item.reason],
          ["当前版本", item.version],
          ["最近跟进依据", item.proof || "暂无"],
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
