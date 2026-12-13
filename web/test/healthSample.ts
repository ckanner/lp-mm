import sample from "./fixtures/operations-new.json" with { type: "json" };

export function reading(elapsed = 0) {
  const snapshot = structuredClone(sample.health);
  snapshot.asOf = new Date(Date.parse(snapshot.asOf) + elapsed).toISOString();
  snapshot.revision = String(BigInt(snapshot.revision) + BigInt(elapsed) * 1000n);
  for (const row of snapshot.items) {
    if (row.kind === "PROCESS" || row.kind === "DATABASE") row.lastHealthyAt = snapshot.asOf;
    const age = row.diagnostics.find((d) => d.label === "ageMs");
    if (age) age.value = String(Number(age.value) + elapsed);
  }
  return snapshot;
}
export function observe(
  snapshot: ReturnType<typeof reading>,
  id: string,
  state: string,
  summary: string,
  code = state,
) {
  const row = snapshot.items.find((item) => item.id === id);
  if (!row) throw new Error("未知检查项");
  row.state = state;
  row.summary = summary;
  row.lastHealthyAt = state === "ONLINE" ? snapshot.asOf : sample.health.asOf;
  row.diagnostics = [
    { label: "code", value: code },
    { label: "ageMs", value: String(Date.parse(snapshot.asOf) - Date.parse(row.lastHealthyAt)) },
  ];
  return row;
}
export function withoutDetails(snapshot: ReturnType<typeof reading>) {
  return { ...snapshot, items: snapshot.items.map((row) => ({ ...row, diagnostics: [] })) };
}
