import type { Disclosure } from "@lpmm/contracts/registry";
import { useLayoutEffect, useState } from "react";

export function watchPrivacy(leave: () => void) {
  const events = ["pagehide", "blur", "beforeprint"];
  for (const name of events) window.addEventListener(name, leave);
  document.addEventListener("visibilitychange", leave);
  return () => {
    for (const name of events) window.removeEventListener(name, leave);
    document.removeEventListener("visibilitychange", leave);
  };
}

export function BankResult({ value, close }: { value: Disclosure; close: () => void }) {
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
            <strong>{value.number}</strong>
            <p className="ops-muted">核验编号　{value.revealId}</p>
          </>
        ) : (
          <p role="alert">授权已过期，账号已隐藏。</p>
        )}
        <button type="button" className="ops-primary" onClick={close}>
          隐藏并返回
        </button>
      </section>
    </main>
  );
}
