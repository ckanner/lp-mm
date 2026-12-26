import { requireShape } from "@lpmm/contracts/operations";
import { type WalletCustomer, walletCustomers } from "@lpmm/contracts/walletreview";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { money, ReadTime } from "./Items";
import type { Desk } from "./navigation";
import { Queue } from "./Remote";
import { WalletCase } from "./WalletCase";
import { WalletFilter } from "./WalletFilter";
import { WalletList } from "./WalletList";
import { applicants, statuses, statusGroups } from "./walletLabels";
import { readsCustomers, reviewsCustomers } from "./walletWrites";
import "./wallet.css";

export function WalletCustomers({ desk }: { desk: Desk }) {
  const { access } = desk;
  const reviews = reviewsCustomers(access);
  if (!readsCustomers(access))
    return <p role="alert">您没有查看钱包客户的权限，请联系管理员核对授权。</p>;
  return (
    <WalletList
      desk={desk}
      page="walletCustomers"
      allowed={reviews}
      detail={(id, back) => <WalletCase key={id} id={id} desk={desk} back={back} />}
    >
      {(open) => (
        <>
          {!reviews && (
            <p className="ops-notice">
              您可以查看名单。打开申请、查看原文和附件、作出决定，需要钱包合规权限。
            </p>
          )}
          <WalletFilter
            access={access}
            name="customers"
            statuses={statusGroups}
            kinds={applicants}
            searchLabel="客户 UID 或申请编号"
          >
            {(query) => (
              <Queue
                path="/wallet/customers"
                access={access}
                filter={query}
                limit={50}
                decode={walletCustomers}
                check={(page) =>
                  requireShape(
                    page.items.every(
                      (row) =>
                        (!query["status"] || row.group === query["status"]) &&
                        (!query["kind"] || row.kind === query["kind"]),
                    ),
                  )
                }
                mark={(page) => ({ snapshot: "", ids: page.items.map((row) => row.uid) })}
                conflict="名单已变化，请从首页重新查看。"
              >
                {(page) => (
                  <section className="ops-detail" aria-label="客户名单">
                    <ReadTime label="名单读取时间" asOf={page.asOf} />
                    {page.items.length === 0 && (
                      <p className="ops-muted">当前条件下没有客户。可以清空筛选后再看。</p>
                    )}
                    <ul className="wallet-list">
                      {page.items.map((row) => (
                        <Row key={row.uid} row={row} open={reviews ? open : undefined} />
                      ))}
                    </ul>
                  </section>
                )}
              </Queue>
            )}
          </WalletFilter>
        </>
      )}
    </WalletList>
  );
}
function Row({
  row,
  open,
}: {
  row: WalletCustomer;
  open: ((id: string, button: HTMLElement) => void) | undefined;
}) {
  const clock = useBusinessTime();
  const name =
    row.content === "NONE"
      ? row.applicationId
        ? "已保存草稿，未提交"
        : "未提交资料"
      : row.content === "SHOWN"
        ? row.name || "未填写姓名"
        : "资料暂不可读";
  return (
    <li>
      <div>
        <strong>{name}</strong>
        <small>{row.uid}</small>
        {row.applicationId && <small>申请 {row.applicationId}</small>}
      </div>
      <dl>
        <div>
          <dt>状态</dt>
          <dd data-group={row.group}>{statuses[row.status]}</dd>
        </div>
        <div>
          <dt>类型</dt>
          <dd>{row.kind ? applicants[row.kind] : "—"}</dd>
        </div>
        <div>
          <dt>国家或地区</dt>
          <dd>{row.country || "—"}</dd>
        </div>
        <div>
          <dt>邮箱</dt>
          <dd>{row.email}</dd>
        </div>
        <div>
          <dt>可用余额</dt>
          <dd>{row.balance === null ? "—" : money(row.balance, "USD")}</dd>
        </div>
        <div>
          <dt>注册时间</dt>
          <dd>{clock.at(row.registeredAt)}</dd>
        </div>
      </dl>
      {open && row.version && (
        <button
          type="button"
          className="ops-secondary"
          aria-label={`打开申请 ${row.applicationId}`}
          onClick={(event) => open(row.applicationId, event.currentTarget)}
        >
          打开申请
        </button>
      )}
    </li>
  );
}
