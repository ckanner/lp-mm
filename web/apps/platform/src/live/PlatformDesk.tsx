import type { Account, Pair } from "@lpmm/contracts/session";
import type { Access } from "@lpmm/session/identity";
import { Customer } from "@lpmm/trading/Customer";
import { Orders } from "@lpmm/trading/Orders";
import { pair } from "@lpmm/trading/pricing";
import { NoAccess } from "@lpmm/ui/Access";
import { useEffect, useMemo, useState } from "react";
import { DealerHost, LiveTicket } from "./DealerHost";
import { portfolio } from "./platformApi";
import "./platform.css";

export function PlatformDesk({ access }: { access: Access }) {
  const { accounts, role } = access.profile;
  const [chosen, select] = useState("");
  const account = accounts.find((a) => a.id === chosen) ?? accounts[0];
  if (!account) return <NoAccess area="交易平台" />;
  const dealer = role === "dealer";
  const body = (blocked: boolean) => {
    return (
      <Workspace
        select={select}
        blocked={blocked}
        key={account.id}
        access={access}
        account={account}
      />
    );
  };
  return dealer ? <DealerHost access={access}>{body}</DealerHost> : body(false);
}
function Workspace({
  select,
  access,
  account,
  blocked,
}: {
  select: (account: string) => void;
  access: Access;
  account: Account;
  blocked: boolean;
}) {
  const { role, authorizationVersion, accounts } = access.profile;
  const [orders, history] = useState(role === "platform-reader");
  const [markets, update] = useState<readonly Pair[]>();
  const [failed, report] = useState(false);

  const client = useMemo(() => portfolio(access, account), [access, account]);
  const archive = useMemo(() => client.archive(markets ?? []), [client, markets]);
  useEffect(() => {
    if (failed) return;
    const controller = new AbortController();
    const { signal } = controller;
    client.directory(signal).then(
      (rows) => {
        if (!signal.aborted) update(rows);
      },
      () => {
        if (!signal.aborted) report(true);
      },
    );
    return () => controller.abort();
  }, [client, failed]);
  const available = markets ?? [];
  const instrument = (market: Pair) => ({ market, account: client.trading(market, available) });
  const [first, ...rest] = available;
  return (
    <>
      <nav className="live-nav" aria-label="交易功能">
        {role === "dealer" ? (
          <div className="live-account">
            <label>
              交易主体
              <select value={account.id} onChange={(e) => select(e.currentTarget.value)}>
                {accounts.map((row) => (
                  <option key={row.id} value={row.id}>
                    {row.name} · {row.internal ? "自营" : "代客"}
                  </option>
                ))}
              </select>
            </label>
          </div>
        ) : (
          <strong>{account.name}</strong>
        )}
        {role === "customer" && (
          <button type="button" aria-pressed={!orders} onClick={() => history(false)}>
            深度下单
          </button>
        )}
        {role === "dealer" && (
          <button type="button" aria-pressed={!orders} onClick={() => history(false)}>
            报价工作台
          </button>
        )}
        <button type="button" aria-pressed={orders} onClick={() => history(true)}>
          成交记录
        </button>
      </nav>
      {failed && (
        <aside className="live-failure" role="alert">
          无法读取授权币对，请检查连接后重试。
          <button
            type="button"
            onClick={() => {
              report(false);
            }}
          >
            重新读取币对
          </button>
        </aside>
      )}
      {!markets && !failed ? (
        <main className="terminal">
          <p role="status">正在核对可用币对…</p>
        </main>
      ) : orders ? (
        <Orders
          name={account.name}
          subject={client.subject}
          authorizationVersion={authorizationVersion}
          pairs={available.map(pair)}
          gateway={archive}
          canDownload={true}
        />
      ) : first ? (
        role === "dealer" ? (
          <LiveTicket
            access={access}
            internal={account.internal}
            blocked={blocked}
            markets={[first, ...rest]}
            account={(market) => client.trading(market, available)}
          />
        ) : (
          <Customer markets={[instrument(first), ...rest.map(instrument)]} />
        )
      ) : (
        <main className="terminal">
          <h1>暂无可交易币对</h1>
          <p>仍可查看历史记录和查询原单。</p>
        </main>
      )}
    </>
  );
}
