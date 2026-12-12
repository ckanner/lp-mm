import { platformView, type Role } from "@lpmm/session/roles";
import { NoAccess } from "@lpmm/ui/Access";
import { lazy, Suspense, useEffect, useState } from "react";

const Archive = lazy(() => import("./OrderSample"));
const Dealer = lazy(() => import("./DealerSample"));
const Customer = lazy(() => import("./CustomerSample"));
const Readonly = lazy(() => import("./Readonly"));

// Local review catalogue only. Production must replace this host, including
// the entire sample chooser, with a validated session and scoped gateways.
const samples = new Map<string, Role>([
  ["dealer", "dealer"],
  ["client", "customer"],
  ["single", "customer"],
  ["orders", "customer"],
  ["readonly", "platform-reader"],
]);
function readSample() {
  return new URLSearchParams(window.location.search).get("sample") ?? "dealer";
}

export function Review() {
  const [sample, setSample] = useState(readSample);
  useEffect(() => {
    const pop = () => setSample(readSample());
    window.addEventListener("popstate", pop);
    return () => window.removeEventListener("popstate", pop);
  }, []);
  const view = platformView(samples.get(sample) ?? null);
  if (view === "denied") return <NoAccess area="交易平台" />;
  const navigation = (
    <nav aria-label="本地评审视角">
      {(
        [
          ["dealer", "交易员核价"],
          ["client", "客户深度"],
          ["single", "单次报价"],
          ["orders", "成交记录"],
          ["readonly", "只读询价"],
        ] as const
      ).map(([id, label]) => (
        <a
          key={id}
          aria-current={id === sample ? "page" : undefined}
          href={`?sample=${id}`}
          onClick={(e) => {
            e.preventDefault();
            if (id === sample) return;
            window.history.pushState(null, "", e.currentTarget.href);
            setSample(id);
          }}
        >
          {label}
        </a>
      ))}
    </nav>
  );
  return (
    <Suspense
      fallback={
        <main className="shell">
          <p role="status">正在载入本地样例…</p>
        </main>
      }
    >
      {view === "readonly" ? (
        <>
          <Readonly />
          <footer className="review-bar shell">{navigation}</footer>
        </>
      ) : (
        <>
          <header className="masthead">
            <div className="review-bar">
              <span className="brand">
                <i aria-hidden="true" />
                LP-MM
              </span>
              {navigation}
              <span className="mode">本地模拟 · 不发送真实订单</span>
            </div>
          </header>
          {view === "dealer" ? (
            <Dealer />
          ) : sample === "orders" ? (
            <Archive />
          ) : (
            <Customer key={sample} single={sample === "single"} />
          )}
        </>
      )}
    </Suspense>
  );
}
