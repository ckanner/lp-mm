import type { Disclosure } from "@lpmm/contracts/registry";
import { useLayoutEffect, useState } from "react";
import { checked, type Payment } from "./movements";

export function watchPrivacy(leave: () => void) {
  const events = ["pagehide", "blur", "beforeprint"];
  for (const name of events) window.addEventListener(name, leave);
  document.addEventListener("visibilitychange", leave);
  return () => {
    for (const name of events) window.removeEventListener(name, leave);
    document.removeEventListener("visibilitychange", leave);
  };
}

function Payout({ payment }: { payment: Payment }) {
  const leg = checked(payment.request.legs[0]);
  const target = checked(payment.directory.recipients.find((row) => row.id === leg.recipientId));
  const bank = checked(target.bank);
  return (
    <>
      <p>
        付款复核　{target.id}　{leg.amount} {leg.currency}　申请 {payment.request.operationId}
      </p>
      <p>
        {bank.holder}　·　{bank.bankName}　·　{bank.region}
      </p>
    </>
  );
}
export function BankResult({
  value,
  close,
  payment,
  accept,
}: {
  value: Disclosure;
  close: () => void;
  payment?: Payment | undefined;
  accept?: () => void;
}) {
  const [end] = useState(() => Math.min(Date.parse(value.expiresAt), Date.now() + 120000));
  const remaining = document.hidden ? 0 : end - Date.now();
  useLayoutEffect(() => {
    const timer = window.setTimeout(close, document.hidden ? 0 : Math.max(0, end - Date.now()));
    const detach = watchPrivacy(close);
    return () => {
      window.clearTimeout(timer);
      detach();
    };
  }, [close, end]);
  return (
    <main className="ops-width ops-main">
      <section className="ops-detail bank-disclosure" aria-label="本次授权查看">
        <h1>银行账号</h1>
        {remaining > 0 ? (
          <>
            <p>仅本次可见。切换窗口、离开页面或到期后立即隐藏。</p>
            {payment && <Payout payment={payment} />}
            <strong>{value.number}</strong>
            <p className="ops-muted">核验编号　{value.revealId}</p>
          </>
        ) : (
          <p role="alert">授权已过期，账号已隐藏。</p>
        )}
        {payment && remaining > 0 && (
          <button
            type="button"
            className="ops-primary"
            onClick={() => (document.hidden || Date.now() >= end ? close() : accept?.())}
          >
            核对一致并隐藏
          </button>
        )}
        <button type="button" className="ops-secondary" onClick={close}>
          隐藏并返回
        </button>
      </section>
    </main>
  );
}
