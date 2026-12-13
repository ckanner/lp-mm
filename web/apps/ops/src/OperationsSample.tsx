import { Positions } from "@lpmm/operations/Cash";
import { Console } from "@lpmm/operations/Console";
import type { Identity } from "@lpmm/operations/configuration";
import { SettlementPanel } from "@lpmm/operations/SettlementPanel";
import { Supervision } from "@lpmm/operations/Supervision";
import { useState } from "react";
import { type DemoResult, localCash } from "./localCash";
import { localOperations, type Scenario } from "./localOperations";
import { localReview, type ReviewScenario } from "./localReview";
import { type AllocationScenario, localSettlement } from "./localSettlement";
import { localMonitoring, type ReadScenario } from "./monitoring";
import type { DepositScenario } from "./settlementFacts";

function Controls({
  selected,
  scenario,
}: {
  selected: Scenario;
  scenario: (value: Scenario) => void;
}) {
  return (
    <label>
      下次保存结果
      <select
        value={selected}
        onChange={(event) => {
          scenario(event.currentTarget.value as Scenario);
        }}
      >
        <option value="normal">正常保存</option>
        <option value="concurrent">他人先行保存</option>
        <option value="lost">回执中断</option>
        <option value="revoked">提交时撤权</option>
      </select>
    </label>
  );
}
export default function OperationsSample({ writable }: { writable: boolean }) {
  const [selected, setNext] = useState<Scenario>("normal");
  const [reviewMode, setReviewMode] = useState<ReviewScenario>("normal");
  const [allocation, setAllocation] = useState<AllocationScenario>("normal");
  const [depositMode, setDepositMode] = useState<DepositScenario>("verified");
  const [cashResult, setCashResult] = useState<DemoResult>("normal");
  const [scope] = useState(() => {
    const identity: Identity = writable
      ? {
          principal: "运营员 08",
          role: "operator",
          authorizationVersion: "5",
          write: [
            "CP-011",
            "CP-012",
            "LIMIT-001",
            "ALERT-01",
            "VENUE-01",
            "ROLE-21",
            "PAIR-01",
            "PAIR-02",
            "PAIR-03",
            "PAIR-04",
            "SETTLEMENT_ALLOCATE",
            "EXTERNAL_REVIEW",
            "CASH_REGISTER",
            "CASH_REVERSE",
            "RECON_FOLLOWUP",
          ],
        }
      : { principal: "复核员 21", role: "ops-reader", authorizationVersion: "5", write: [] };
    const service = localOperations(identity, () => setNext("normal"));
    const cash = localCash(identity, service.active, undefined, () => setCashResult("normal"));
    const settlement = localSettlement({
      identity,
      active: service.active,
      catalogue: service.snapshot,
      cash: cash.gateway.current,
      post: cash.post,
      consumed: () => setAllocation("normal"),
    });
    const review = localReview(identity, service.active, () => setReviewMode("normal"));
    return {
      settlement,
      identity,
      service,
      cash,
      review,
      monitor: localMonitoring(cash.gateway.current, review.gateway.current),
    };
  });
  const { identity, service, monitor, cash, review, settlement } = scope;
  const [mode, select] = useState<ReadScenario>("normal");
  return (
    <Console
      catalogue={service.snapshot()}
      gateway={service.gateway}
      identity={identity}
      panels={{
        risk: ({ visit }) => (
          <Supervision gateway={monitor.gateway} visit={visit} canTraceExternal />
        ),
        positions: (context) => (
          <Positions
            key={context.target}
            context={context}
            queries={monitor.gateway}
            cash={cash.gateway}
            review={review.gateway}
            reviewTools={
              context.writable && (
                <label className="ops-scenario review-scenario">
                  本地回报场景
                  <select
                    value={reviewMode}
                    disabled={context.locked}
                    onChange={(event) => {
                      const mode = event.currentTarget.value as ReviewScenario;
                      setReviewMode(mode);
                      review.choose(mode);
                    }}
                  >
                    <option value="normal">正常核查</option>
                    <option value="fill-first">迟到成交先到</option>
                    <option value="cancel-first">撤余确认先到</option>
                    <option value="empty">场所原单查空</option>
                    <option value="lost">回执中断</option>
                    <option value="denied">授权失效</option>
                  </select>
                  <small>
                    样例凭据　V-419 全成 · V-CANCEL 撤余 · V-PART 部成 · V-GAP 撤余缺明细
                  </small>
                </label>
              )
            }
            tools={
              context.writable && (
                <label className="ops-scenario">
                  下次登记响应
                  <select
                    value={cashResult}
                    disabled={context.locked}
                    onChange={(event) => {
                      const mode = event.currentTarget.value as DemoResult;
                      setCashResult(mode);
                      cash.choose(mode);
                    }}
                  >
                    <option value="normal">正常回应</option>
                    <option value="lost">回执中断</option>
                    <option value="denied">授权失效</option>
                  </select>
                </label>
              )
            }
          />
        ),
      }}
      afterDetail={{
        prices: ({ visit }) => (
          <button
            type="button"
            className="ops-secondary"
            onClick={() => visit("positions", "O-2088")}
          >
            查看关联订单 O-2088
          </button>
        ),

        parties: (context, item) => (
          <>
            {context.writable &&
              (item.id === "CP-012" ? (
                <label className="ops-scenario">
                  预存样例
                  <select
                    value={depositMode}
                    onChange={(event) => {
                      const mode = event.currentTarget.value as DepositScenario;
                      setDepositMode(mode);
                      settlement.scenario(mode);
                    }}
                  >
                    <option value="verified">评级 A · 4 倍</option>
                    <option value="lower">降至 1 倍</option>
                    <option value="missing">评级失效</option>
                    <option value="withdrawal">冻结 20 万</option>
                    <option value="offset">预存抵付 10 万</option>
                  </select>
                </label>
              ) : (
                <label className="ops-scenario">
                  下次分配响应
                  <select
                    value={allocation}
                    disabled={context.locked}
                    onChange={(event) => {
                      const mode = event.currentTarget.value as AllocationScenario;
                      setAllocation(mode);
                      settlement.choose(mode);
                    }}
                  >
                    <option value="normal">正常回应</option>
                    <option value="conflict">版本更新</option>
                    <option value="lost">回执中断</option>
                    <option value="denied">授权失效</option>
                  </select>
                </label>
              ))}
            <SettlementPanel
              key={[item.id, item.version, depositMode].join("/")}
              context={context}
              party={item.id}
              gateway={settlement.gateway}
            />
          </>
        ),
      }}
      tools={({ section, writable }) => (
        <aside className="ops-fixture" aria-label="本地评审设置">
          <strong>本地模拟 · 无资金划转</strong>
          <nav aria-label="本地评审视角">
            <a href="?sample=reader">只读样例</a>
            <a href="?sample=operator">操作样例</a>
            <a href="?sample=legacy">交收复核</a>
          </nav>
          {section === "risk" && (
            <label>
              风险读取场景
              <select
                value={mode}
                onChange={(event) => {
                  const selected = event.target.value as ReadScenario;
                  select(selected);
                  monitor.choose(selected);
                }}
              >
                <option value="normal">正常快照</option>
                <option value="old">旧版本</option>
                <option value="expired">过期数据</option>
                <option value="failure">读取失败</option>
              </select>
            </label>
          )}
          {writable && ["settings", "parties", "pairs"].includes(section) && (
            <Controls
              selected={selected}
              scenario={(next) => {
                setNext(next);
                service.scenario(next);
              }}
            />
          )}
        </aside>
      )}
    />
  );
}
