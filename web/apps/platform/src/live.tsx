import { AccessGate } from "@lpmm/session/AccessGate";
import { mount } from "@lpmm/ui/Desk";
import { lazy, Suspense } from "react";

const PlatformDesk = lazy(() =>
  import("./live/PlatformDesk").then((module) => ({ default: module.PlatformDesk })),
);
window.history.replaceState(null, "", "/app");
mount(
  <AccessGate area="platform">
    {(access) => (
      <Suspense
        fallback={
          <main className="shell">
            <p role="status">正在载入交易平台…</p>
          </main>
        }
      >
        <PlatformDesk access={access} />
      </Suspense>
    )}
  </AccessGate>,
);
