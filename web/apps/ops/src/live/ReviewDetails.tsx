import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";
import { useRef, useState } from "react";
import { flushSync } from "react-dom";
import { exact, money } from "./Items";
import { type ArchivedCase, type Case, observation, type ReviewReceipt } from "./reviewPages";

const perGroup = 10;
type Preview = NonNullable<Case["preview"]>;
const status = {
  ACCEPTED: "场所已受理",
  PARTIAL: "部分成交",
  FILLED: "完整成交",
  CANCELED: "场所已撤余",
  REJECTED: "场所拒绝",
};
export function summary(preview: Preview, base: string) {
  return [
    ["场所订单号", preview.remoteId],
    ["场所状态", status[preview.status]],
    ["场所累计成交", money(preview.filled, base)],
  ] as const;
}

type Match = "尚无同号入账" | "已入账同号，原始明细一致" | "同号成交不一致";
function compare(fill: Preview["fills"][number], posted: Case["fills"][number] | undefined): Match {
  if (!posted) return "尚无同号入账";
  if (
    fill.comparison === "DIFFERENT" ||
    exact(posted.quantity, 18) !== exact(fill.quantity, 18) ||
    exact(posted.price, 18) !== exact(fill.price, 18) ||
    posted.at !== fill.at
  )
    return "同号成交不一致";
  return "已入账同号，原始明细一致";
}

export function matchReview(item: ArchivedCase) {
  const preview = observation(item);
  // Group only the display. The two streams have independent orderings,
  // and the counterpart of a trade may be many pages away.
  const known = new Map(item.fills.map((f) => [f.fillId, f]));
  const incoming = preview?.fills ?? [];
  const observed = new Set(incoming.map((f) => f.fillId));
  const missing = preview ? item.fills.filter((f) => !observed.has(f.fillId)) : [];
  const rows = incoming.map((fill) => {
    const posted = known.get(fill.fillId);
    return { fill, posted, match: compare(fill, posted) };
  });
  const differences = rows.filter((row) => row.match === "同号成交不一致");
  return { item, preview, observed, rows, missing, differences };
}

export function ReviewDetails({ report }: { report: ReturnType<typeof matchReview> }) {
  const { at } = useBusinessTime();
  const [group, select] = useState(0);
  const grid = useRef<HTMLDivElement>(null);
  const { item, preview, observed, rows, missing, differences } = report;
  const [base, counter] = item.pair.split("/") as [string, string];
  const groups = Math.ceil(Math.max(rows.length, item.fills.length) / perGroup);
  const start = group * perGroup;
  const observedGroup = rows.slice(start, start + perGroup);
  const bookedGroup = item.fills.slice(start, start + perGroup);
  function locate(index: number, side: "observed" | "posted") {
    // The destination might not be mounted yet. Move focus after rendering
    // the requested group, even on keyboard activation in a narrow column.
    flushSync(() => select(Math.floor(index / perGroup)));
    grid.current
      ?.querySelectorAll<HTMLElement>(`.review-${side} .live-note`)
      [index % perGroup]?.focus();
  }
  return (
    <>
      {groups > 1 && (
        <div className="review-pages">
          <div className="ops-actions">
            <button
              className="ops-secondary"
              type="button"
              disabled={group === 0}
              onClick={() => select(group - 1)}
            >
              上一组
            </button>
            <span aria-live="polite">
              第 {group + 1} / {groups} 组
            </span>
            <button
              className="ops-secondary"
              type="button"
              disabled={group === groups - 1}
              onClick={() => select(group + 1)}
            >
              下一组
            </button>
            <button
              className="ops-secondary"
              type="button"
              disabled={group === groups - 1}
              onClick={() => select(groups - 1)}
            >
              末组
            </button>
            <form
              className="review-go"
              onSubmit={(event) => {
                event.preventDefault();
                const input = event.currentTarget.elements.namedItem("group") as HTMLInputElement;
                const n = input.valueAsNumber;
                if (Number.isInteger(n) && n >= 1 && n <= groups) {
                  select(n - 1);
                  input.value = "";
                }
              }}
            >
              <label>
                跳至组号
                <input type="number" name="group" min={1} max={groups} required />
              </label>
              <button className="ops-secondary" type="submit">
                跳转
              </button>
            </form>
          </div>
          <p className="ops-muted">
            已收齐逐笔。两侧分别按原始顺序分组，每组最多 {perGroup} 笔。请按成交编号核对。
          </p>
          {differences.length > 0 && (
            <button
              className="ops-secondary"
              type="button"
              onClick={() =>
                locate(
                  rows.findIndex((row) => row.match === "同号成交不一致"),
                  "observed",
                )
              }
            >
              定位首笔同号差异（{differences.length}）
            </button>
          )}
          {missing.length > 0 && (
            <button
              className="ops-secondary"
              type="button"
              onClick={() =>
                locate(
                  item.fills.findIndex((fill) => !observed.has(fill.fillId)),
                  "posted",
                )
              }
            >
              定位首笔缺失（{missing.length}）
            </button>
          )}
        </div>
      )}
      <div className="live-columns review-columns" ref={grid}>
        {preview && (
          <section className="review-observed" aria-label="待核查成交明细">
            <div className="ops-heading">
              <h3>待核查成交明细</h3>
              <span>{preview.fills.length} 笔</span>
            </div>
            <p className="ops-muted">
              本次回报待核实，尚未入账。场所累计成交包含已入账的同号成交，核实时只计算一次。
            </p>
            <Facts
              values={[
                ...summary(preview, base),
                ["凭据", item.proof],
                ["回报时点", at(preview.at)],
              ]}
            />
            {missing.length > 0 && (
              <p className="ops-notice" data-warn="true">
                本次回报缺少已入账成交 {missing.length} 笔，请核对已入账侧标记。
              </p>
            )}
            {observedGroup.length === 0 && (
              <p className="ops-muted">
                {rows.length ? "待核查成交已在前组列完。" : "场所未返回逐笔成交。"}
              </p>
            )}
            {observedGroup.map(({ fill, match, posted }) => (
              <div className="live-note" key={fill.fillId} tabIndex={-1}>
                <strong>{fill.fillId}</strong>
                <p className="review-match" data-warn={match === "同号成交不一致"}>
                  {match}
                </p>
                <Facts
                  values={[
                    ["数量", money(fill.quantity, base)],
                    ["单价", money(fill.price, counter)],
                    ["手续费", money(fill.fee, fill.feeAsset)],
                    ["成交时点", at(fill.at)],
                  ]}
                />
                {posted && match === "同号成交不一致" && (
                  <div className="review-original">
                    <p>原入账记录 · 还需核对费用及原始成交时点</p>
                    <Facts
                      values={[
                        ["原入账数量", money(posted.quantity, base)],
                        ["原入账单价", money(posted.price, counter)],
                        ["原成交时点", at(posted.at)],
                        ["原凭据", posted.proof || "未知"],
                      ]}
                    />
                  </div>
                )}
              </div>
            ))}
          </section>
        )}
        <section className="review-posted" aria-label="已确认成交明细">
          <div className="ops-heading">
            <h3>已确认成交明细</h3>
            <span>{item.fills.length} 笔</span>
          </div>
          {bookedGroup.length === 0 && (
            <p className="ops-muted">
              {item.fills.length ? "已入账成交已在前组列完。" : "暂无可核实的逐笔成交。"}
            </p>
          )}
          {bookedGroup.map((fill) => (
            <div key={fill.fillId} className="live-note" tabIndex={-1}>
              <strong>{fill.fillId}</strong>
              {preview && !observed.has(fill.fillId) && (
                <p className="review-match" data-warn="true">
                  本次回报未提供该成交
                </p>
              )}
              <Facts
                values={[
                  ["数量", money(fill.quantity, base)],
                  ["单价", money(fill.price, counter)],
                  ["成交时点", at(fill.at)],
                  ["凭据", fill.proof || "未知"],
                ]}
              />
            </div>
          ))}
        </section>
      </div>
    </>
  );
}
export function Archive({ receipt }: { receipt: ReviewReceipt }) {
  const { at } = useBusinessTime();
  const [open, toggle] = useState(false);
  const item = receipt.current;
  const base = item.pair.slice(0, item.pair.indexOf("/"));
  return (
    <details
      className="ops-detail review-archive"
      onToggle={(event) => toggle(event.currentTarget.open)}
    >
      <summary>
        查看原核查回执 · {item.externalId} · 版本 {item.revision}
      </summary>
      {open && (
        <>
          <p className="ops-muted">以下为申请当时的只读快照，最新状态请查原外单。</p>
          <Facts
            values={[
              ["原申请号", receipt.operationId],
              ["回执状态", receipt.status],
              ["外单号", item.externalId],
              ["场所原号", "clientId" in item ? item.clientId : "旧回执未附场所原号和待核明细"],
              ["场所 / 账户", `${item.venue} / ${item.account}`],
              ["币对", item.pair],
              ["回执快照", at(item.asOf)],
              ["已确认成交", money(item.confirmed, base)],
              ["仍在途", money(item.held, base)],
              ["已释放", money(item.released, base)],
            ]}
          />
          <ReviewDetails report={matchReview(item)} />
        </>
      )}
    </details>
  );
}
