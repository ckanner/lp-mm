import type { TraceReport } from "@lpmm/operations/queries";
import { Supervision } from "@lpmm/operations/Supervision";
import { Trace } from "@lpmm/operations/Trace";
import { useMemo } from "react";
import { AuditLog } from "./AuditLog";
import { Balances, Journals } from "./BooksPanel";
import { Cash } from "./Cash";
import { Catalogue } from "./Catalogue";
import { Checkup } from "./Checkup";
import { Customers } from "./Customers";
import { Health } from "./Health";
import { Movements } from "./MovementsPanel";
import { monitoring } from "./monitoring";
import type { Desk, Place } from "./navigation";
import { PolicyBoard } from "./PolicyBoard";
import { Recipients } from "./Recipients";
import { ReconBoard } from "./ReconBoard";
import { Reconciliation } from "./Reconciliation";
import { RegistryPanel } from "./RegistryPanel";
import { Review } from "./Review";
import { Capacity, Settlement } from "./Settlement";
import { Staff } from "./Staff";
import { authorized } from "./transactions";
import { WalletCustomers } from "./WalletCustomers";
import { WalletRecoveries } from "./WalletRecoveries";

export function Workbench({ desk, active }: { desk: Desk; active: Place }) {
  const gateway = useMemo(() => monitoring(desk.access), [desk.access]);
  switch (active.tool) {
    case "balances":
      return <Balances desk={desk} />;
    case "journals":
      return <Journals desk={desk} />;
    case "rules":
    case "activePairs":
    case "venues":
      return <PolicyBoard desk={desk} page={active.tool} />;
    case "checkup":
    case "guides":
      return <Checkup desk={desk} page={active.tool} />;
    case "recipients":
      return <Recipients desk={desk} />;
    case "dictionaries":
    case "externals":
    case "accounts":
      return <RegistryPanel desk={desk} page={active.tool} />;
    case "health":
      return <Health access={desk.access} />;
    case "staff":
      return <Staff desk={desk} />;
    case "actions":
      return <AuditLog desk={desk} scope="operations" />;
    case "changes":
      return <AuditLog desk={desk} scope="configuration" />;
    case "catalogue":
      return <Catalogue context={desk} section={active.section} />;
    case "users":
      return <Customers desk={desk} />;
    case "capacity":
      return <Capacity desk={desk} />;
    case "settlement":
      return <Settlement desk={desk} />;
    case "watch":
      return (
        <Supervision
          autoRefresh
          gateway={gateway}
          visit={(_section, target) => desk.open("trace", target)}
          canTraceExternal={
            authorized(desk.access, "RISK_READ") && authorized(desk.access, "EXTERNAL_READ")
          }
          showDifferences={authorized(desk.access, "RECON_READ")}
          openBatch={(id) => desk.open("differences", id)}
        />
      );
    case "trace":
      return (
        <Trace
          initial={desk.target}
          externalOnly={desk.origin?.traceKind ?? !!desk.fromRisk}
          gateway={gateway}
          visit={() => desk.open("watch")}
          links={(report) => <Links desk={desk} report={report} />}
        />
      );
    case "movements":
      return <Movements desk={desk} />;
    case "cash":
      return <Cash desk={desk} />;
    case "reconboard":
      return <ReconBoard desk={desk} />;
    case "differences":
      return <Reconciliation desk={desk} />;
    case "review":
      return <Review desk={desk} />;
    case "walletCustomers":
      return <WalletCustomers desk={desk} />;
    case "walletRecoveries":
      return <WalletRecoveries desk={desk} />;
  }
}
function Links({ desk, report }: { desk: Desk; report: TraceReport }) {
  const batch = report.batch;
  // Broker orders are traceable but the review workflow only accepts spot orders.
  const orders = new Set(
    report.legs.flatMap((leg) => (leg.type === "SPOT" ? leg.external.map((item) => item.id) : [])),
  );
  return (
    <div className="ops-actions">
      {batch && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() => desk.open("differences", batch.id)}
        >
          查看对账批次 {batch.id}
        </button>
      )}
      {authorized(desk.access, "SETTLEMENT_READ") && (
        <button
          type="button"
          className="ops-secondary"
          onClick={() => desk.open("settlement", report.obligationId)}
        >
          查看履约 {report.obligationId}
        </button>
      )}
      {authorized(desk.access, "EXTERNAL_READ") &&
        [...orders].map((id) => (
          <button
            type="button"
            className="ops-secondary"
            key={id}
            onClick={() => desk.open("review", id)}
          >
            核查外单 {id}
          </button>
        ))}
    </div>
  );
}
