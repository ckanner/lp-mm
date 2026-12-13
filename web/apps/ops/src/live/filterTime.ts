import type { businessTime } from "@lpmm/ui/BusinessTime";

export type Clock = ReturnType<typeof businessTime>;
const day = 86400000;

// Resolve the wall clock on both sides of an offset change. A gap has no
// candidate and a repeated minute has two. Never silently pick either side.
export function toUTC(clock: Clock, value: string) {
  if (!/^[1-9]\d{3}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value)) return;
  const iso = `${value}:00.000Z`;
  const nominal = Date.parse(iso);
  if (!Number.isFinite(nominal) || new Date(nominal).toISOString() !== iso) return;
  const wall = (ms: number) =>
    `${clock.at(new Date(ms).toISOString()).slice(0, 23).replace(" ", "T")}Z`;
  const matches = new Set<string>();
  for (const probe of [nominal - day, nominal, nominal + day]) {
    const delta = Date.parse(wall(probe)) - probe;
    if (!Number.isFinite(delta)) continue;
    const candidate = nominal - delta;
    if (wall(candidate) === iso) matches.add(new Date(candidate).toISOString());
  }
  return matches.size === 1 ? [...matches][0] : undefined;
}
