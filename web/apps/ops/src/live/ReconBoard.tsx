import { batches, requireShape } from "@lpmm/contracts/operations";
import * as w from "@lpmm/contracts/reconboard";
import { businessTime } from "@lpmm/ui/BusinessTime";
import { useRef, useState } from "react";
import { distinct, ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { ReconRows } from "./ReconRows";
import { Queue } from "./Remote";
import { batchTime, type Cut, checkBoard, type Filter } from "./reconChecks";
import "./recon.css";

const views = { layer: "按层看", currency: "按币种看", issues: "异常清单" };
const layers = {
  TRIAL: [
    "一层 · 账本",
    "逐币相加全部带符号余额，结果应为零。",
    "不平须查分录和期初，借贷平衡仍可能同时漏记两边。",
  ],
  TRADING: [
    "二层 · 交易",
    "期末持仓－期初持仓＝客户腿净量＋外部成交净量。交易余额核对实际应收应付、场所成交和换汇本金。费用单列，拆出的风险腿不直接当作收付，错户差额逐户列出。",
    "核对持仓滚动、价格复算和资金记录。内部一致仍需查独立外部凭据。",
  ],
  EXTERNAL: [
    "三层 · 外部",
    "实测－账面＝差额。按账户、币种核对容差，场所可用和冻结还需合计复核。",
    "缺失数据或映射须补证；容差内仍显示原差额。外部相符无法证明每笔归属。",
  ],
  ORDER: [
    "逐单 · 场所",
    "逐单比较场所与内部状态、数量、成交明细及手续费，核对成交合计。",
    "一致只说明订单证据相符。另查余额，不能把净对冲分配给某个客户。",
  ],
  SETTLEMENT: [
    "交收 · 履约",
    "原义务－可核实分配＝未清余额。收齐并完成交付后才可释放原占用。",
    "分别复看实收、交付、预存和占用。不将预存、合同或待确认流水当作实收。",
  ],
} as const;
const codes = {
  "": "",
  "RECON-01": "持仓变动",
  "RECON-02": "场所订单",
  "RECON-03": "场所库存",
  "RECON-04": "逐币试算",
  "RECON-05": "交易科目",
  "RECON-06": "持仓滚动",
  "RECON-07": "价格复算",
  "RECON-08": "经纪商头寸和保证金",
  "RECON-09": "银行余额",
  "SETTLE-01": "客户实收",
  "SETTLE-02": "交付",
  "SETTLE-03": "预存抵付",
  "SETTLE-04": "占用释放",
};
const scope = {
  CAPTURED: "已保留银行账户范围",
  NO_ENABLED_BANKS: "已确认无启用银行户",
  UNCONFIRMED: "尚未确认银行范围",
  NO_SNAPSHOT: "原截点缺银行快照",
};
const status = { MATCH: "相符", DIFFERENCE: "有差异", UNKNOWN: "待补数据", EMPTY: "无可比项" };
type Props = { desk: Desk };
type Batch = ReturnType<typeof batches>["items"][number];
export function ReconBoard({ desk }: Props) {
  const entity = desk.access.profile.organization;
  const [active, pick] = useState<Cut | undefined>(() =>
    desk.target ? { entity, batch: desk.target } : undefined,
  );
  if (active)
    return (
      <section className="recon">
        <div className="ops-heading">
          <h2>对账批次　{active.batch}</h2>
          <button type="button" className="ops-secondary" onClick={() => pick(undefined)}>
            返回批次列表
          </button>
        </div>
        <Board desk={desk} cut={active} />
      </section>
    );
  const choose = (item: Batch) =>
    pick({ entity, batch: item.id, zone: item.zone, owner: item.owner, asOf: item.asOf });
  return (
    <Queue
      access={desk.access}
      path="/reconciliations"
      filter={{}}
      limit={50}
      decode={batches}
      check={(page) => {
        distinct(page.items.map((r) => r.id));
        for (const row of page.items) {
          requireShape(row.entity === entity && w.batchPattern.test(row.id));
          businessTime(row.zone);
        }
      }}
    >
      {(page) => (
        <>
          <ReadTime label="批次列表快照" asOf={page.asOf} />
          {page.items.length ? (
            <section aria-label="选择对账批次">
              <p className="ops-muted">
                选择原始截点查看银行观测与最新核实情况。批次时间按当时的业务时区显示。
              </p>
              {page.items.map((item) => (
                <button
                  className="policy-line"
                  type="button"
                  key={item.id}
                  onClick={() => choose(item)}
                >
                  <strong>{item.id}</strong>
                  <span>{item.owner}</span>
                  <span>{businessTime(item.zone).at(item.asOf)}</span>
                  <span>查看</span>
                </button>
              ))}
            </section>
          ) : (
            <p className="ops-detail">暂无可读的对账批次。</p>
          )}
        </>
      )}
    </Queue>
  );
}
type Selected = Props & { cut: Cut };
function Board({ desk, cut }: Selected) {
  const [active, change] = useState<{ filter: Filter; epoch: number }>({
    filter: { view: "layer" },
    epoch: 0,
  });
  const [symbol, edit] = useState("");
  const filter = active.filter;
  const valid = !symbol || /^[A-Z][A-Z0-9]{1,11}(?:\/[A-Z][A-Z0-9]{1,11})?$/.test(symbol);
  function select(next: Filter) {
    edit(next.asset ?? "");
    change({ filter: next, epoch: active.epoch + 1 });
  }
  return (
    <>
      <fieldset className="check-options" aria-label="对账视图">
        {(Object.keys(views) as (keyof typeof views)[]).map((id) => (
          <button
            key={id}
            type="button"
            aria-pressed={filter.view === id}
            onClick={() => select({ ...filter, view: id })}
          >
            {views[id]}
          </button>
        ))}
      </fieldset>
      <form
        className="recon-filters"
        onSubmit={(e) => {
          e.preventDefault();
          if (!valid) return;
          const { asset: _, ...next } = filter;
          select(symbol ? { ...next, asset: symbol } : next);
        }}
      >
        <label>
          限定币种或币对
          <input
            value={symbol}
            placeholder="例如 USD 或 BTC/USDT"
            onChange={(e) => edit(e.currentTarget.value)}
            maxLength={25}
          />
        </label>
        <button type="submit" className="ops-primary" disabled={!valid}>
          应用筛选
        </button>
        <button
          type="button"
          className="ops-secondary"
          onClick={() => select({ view: filter.view })}
        >
          清除筛选
        </button>
        <button type="button" className="ops-secondary" onClick={() => select(filter)}>
          刷新批次
        </button>
      </form>
      {symbol !== (filter.asset ?? "") ? (
        <p className="ops-notice">筛选已修改，请输入大写币种或币对并应用筛选。</p>
      ) : (
        <Snapshot key={active.epoch} desk={desk} cut={cut} filter={filter} select={select} />
      )}
    </>
  );
}
function Snapshot({
  desk,
  cut,
  filter,
  select,
}: Selected & { filter: Filter; select: (next: Filter) => void }) {
  const token = useRef("");
  const [formula, explain] = useState<w.Layer>();
  function toggle(layer: w.Layer) {
    const { layer: current, ...rest } = filter;
    select(current === layer ? rest : { ...rest, layer });
  }
  return (
    <Queue
      access={desk.access}
      path={`/reconciliations/${cut.batch}/board`}
      filter={{ ...filter }}
      limit={50}
      decode={w.page}
      check={(page) => {
        const next = checkBoard(page, cut, filter, !token.current);
        requireShape(!token.current || next === token.current);
        token.current = next;
      }}
    >
      {(page) => (
        <>
          <header className="recon-summary">
            <p>
              <strong data-state={page.state}>全批　{status[page.state]}</strong>　{page.day} ·{" "}
              {page.zone}　·　责任人 {page.owner}
            </p>
            <p>
              原始截点　{batchTime(page.zone, page.asOf)}　·　{scope[page.bankScope]}
            </p>
          </header>
          <div className="recon-layers">
            {page.layers.map((item) => (
              <section key={item.layer}>
                <button
                  type="button"
                  aria-pressed={item.layer === filter.layer}
                  onClick={() => toggle(item.layer)}
                >
                  {layers[item.layer][0]}
                  <strong data-state={item.state}>
                    {status[item.state]} · {item.count} 项
                  </strong>
                  <span>
                    未解释 {item.unexplained}　缺数 {item.missing}
                  </span>
                </button>
                <button
                  type="button"
                  aria-expanded={formula === item.layer}
                  aria-label={`核对口径 · ${layers[item.layer][0]}`}
                  onClick={() => explain(formula === item.layer ? undefined : item.layer)}
                >
                  核对口径
                </button>
              </section>
            ))}
          </div>
          {formula && (
            <section className="recon-formula" aria-label="本层核对口径">
              <h3>{layers[formula][0]}</h3>
              <p>{layers[formula][1]}</p>
              <p>{layers[formula][2]}</p>
              <div>
                {page.checks
                  .filter((c) => c.layer === formula)
                  .map((c) => (
                    <p key={c.code}>
                      <strong>{codes[c.code]}</strong>　{c.code}
                      <br />
                      {status[c.state]}　{c.count} 项 · 红 {c.differences} · 黄 {c.missing}
                    </p>
                  ))}
              </div>
            </section>
          )}
          <p className="ops-muted">
            点击上方层级可筛选，再点取消。顶部汇总始终按全批展示。已核实项保留原色，关联凭证冲正后将重新计入未解释差异。
          </p>
          <h2 className="recon-heading">
            {views[filter.view]}　{filter.layer ? layers[filter.layer][0] : "全部层级"}　·　本页{" "}
            {page.items.length} 项
          </h2>
          <ReconRows page={page} desk={desk} />
        </>
      )}
    </Queue>
  );
}
