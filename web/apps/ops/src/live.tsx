import { AccessGate } from "@lpmm/session/AccessGate";
import { mount } from "@lpmm/ui/Desk";
import { lazy, Suspense } from "react";

const Operations = lazy(() => import("./live/Operations"));
window.history.replaceState(null, "", "/app");
mount(
  <AccessGate area="ops">
    {(access) => (
      <Suspense
        fallback={
          <main className="shell">
            <p role="status">正在载入运营中心…</p>
          </main>
        }
      >
        <Operations access={access} />
      </Suspense>
    )}
  </AccessGate>,
);
