import { operationsView, type Role } from "@lpmm/session/roles";
import { NoAccess } from "@lpmm/ui/Access";
import { Desk, Facts, mount } from "@lpmm/ui/Desk";

const cases = [
  {
    id: "S-5816",
    name: "远岸投资",
    context: "BTC / HKD",
    status: "部分已收",
    value: "欠款待核对",
    reference: "O-5816",
    model: "授信后结算",
    label: "仍需收取",
    amount: "24,670.20 HKD",
    facts: [
      ["应收", "54,670.20 HKD"],
      ["已收", "30,000.00 HKD"],
      ["待交付", "0.10 BTC"],
      ["本单未结占用", "7,009.00 USD"],
    ],
    note: "已核实首笔来款。款项未收齐，暂不交付。收齐后仍须核实交付凭据才能结清。",
  },
  {
    id: "C-012",
    name: "河湾资产",
    context: "USD",
    status: "预存已核实",
    value: "评级 A",
    reference: "IN-109",
    model: "预存模式",
    label: "合格本金",
    amount: "500,000.00 USD",
    facts: [
      ["评级倍数", "4 倍"],
      ["交易上限", "2,000,000.00 USD"],
      ["原未结占用", "1,200,000.00 USD"],
    ],
    note: "评级倍数只影响交易上限。收款和交付须核对实际资金与独立凭据。",
  },
] as const;

export function Review({ assignedRole }: { assignedRole: Role | null }) {
  if (operationsView(assignedRole) !== "readonly") return <NoAccess area="内网运营" />;
  return (
    <Desk area="内网运营" title="交收复核" listTitle="待复核记录" records={cases}>
      {(item) => (
        <>
          <p className="context">
            {item.model}　·　{item.model === "授信后结算" ? "关联订单" : "到账凭据"}{" "}
            {item.reference}
          </p>
          <div className="highlight">
            <span>{item.label}</span>
            <strong>{item.amount}</strong>
          </div>
          <Facts values={item.facts} />
          <div className="notice">
            <h3>核查要点</h3>
            <p>{item.note}</p>
          </div>
        </>
      )}
    </Desk>
  );
}

// This fixture is never a source of real permissions.
mount(<Review assignedRole="ops-reader" />);
