import * as wire from "@lpmm/contracts/operations";
import { batchPattern } from "@lpmm/contracts/reconboard";
import { validID } from "@lpmm/contracts/session";
import { Ambiguous, NoReadAccess, type QueryGateway, TraceChanged } from "@lpmm/operations/queries";
import type { Access } from "@lpmm/session/identity";
import { units } from "@lpmm/ui/Amount";
import { readTrace } from "./tracePages";
import { authorized } from "./transactions";

const state = { MATCH: "MATCHED", ALERT: "DIFFERENCE", EMPTY: "UNVERIFIED" } as const;

function visible(access: Access, report: ReturnType<typeof wire.trace>) {
  const { batch, legs, page } = report;
  if (batch)
    wire.requireShape(
      authorized(access, "RECON_READ") &&
        batch.entity === access.profile.organization &&
        batchPattern.test(batch.id) &&
        (batch.summaryOnly === undefined
          ? batch.findingCount === String(batch.findings.length)
          : batch.summaryOnly && !batch.findings.length && !batch.cursors.length),
    );
  const external = authorized(access, "EXTERNAL_READ"),
    cash = authorized(access, "CASH_READ");
  if (page) {
    wire.requireShape(external || !page.orderCount);
    wire.requireShape(cash || !page.entryCount);
  }
  if (!external) wire.requireShape(legs.every((leg) => !leg.external.length));
  if (!cash) wire.requireShape(!report.entries.length);
  if (!external || !cash)
    wire.requireShape(
      report.evidence.every(
        (voucher) =>
          (cash && voucher.id.startsWith("J-CASH-")) || (external && voucher.id.startsWith("V-")),
      ),
    );
}

export function monitoring(access: Access): QueryGateway {
  async function read<T>(
    path: string,
    decode: wire.Decoder<T>,
    signal: AbortSignal,
    cursor = "",
    reference?: string,
  ) {
    const query = new URLSearchParams();
    if (reference) query.set("reference", reference);
    if (cursor) query.set("cursor", cursor);
    const { status, body } = await access.request(path, {
      signal,
      ...(query.size && { query }),
    });
    if (status === 404) return;
    if (status === 403) throw new NoReadAccess();
    if (status === 409 && wire.read(wire.issue, body).code === "VERSION_CONFLICT") {
      if (cursor) throw new TraceChanged();
      throw new Ambiguous();
    }
    wire.requireShape(status === 200);
    return wire.read(decode, body);
  }
  return {
    async risk(signal) {
      const report = await read("/risk", wire.risk, signal);
      if (!report) return;
      const { differenceSummary, differences } = report;
      wire.requireShape(differences.length <= 100);
      if (!authorized(access, "RECON_READ"))
        wire.requireShape(!differenceSummary && !differences.length);
      if (differenceSummary)
        wire.requireShape(!differences.length && batchPattern.test(differenceSummary.batch));
      const ids = new Set<string>();
      const positions = report.positions.map(({ externalOrderId, dueAt, ...row }) => {
        wire.requireShape(!ids.has(row.pair));
        ids.add(row.pair);
        if (row.reason === "WAITING") wire.requireShape(!!dueAt);
        if (
          row.reason === "UNVERIFIED" ||
          row.reason === "WAITING" ||
          units(row.pending, 18) !== 0n
        )
          wire.requireShape(row.sendable === null || units(row.sendable, 18) === 0n);
        return {
          ...row,
          ...(externalOrderId ? { externalOrderId } : {}),
          ...(dueAt ? { dueAt } : {}),
        };
      });
      return { ...report, positions };
    },
    async trace(reference, signal) {
      wire.ref(reference);
      // Only ordinary IDs belong in the path. Keep venue identifiers opaque,
      // including embedded slashes and dot segments, on every continuation.
      const short = validID(reference);
      const path = short ? `/traces/${reference}` : "/traces";
      const subject = JSON.stringify(access.profile);
      function active() {
        signal.throwIfAborted();
        if (
          JSON.stringify(access.profile) !== subject ||
          !(Date.parse(access.profile.expiresAt) > Date.now()) ||
          (access.profile.role !== "operator" && access.profile.role !== "ops-reader") ||
          !authorized(access, "RISK_READ")
        )
          throw new NoReadAccess();
      }
      const report = await readTrace(async (cursor) => {
        active();
        const part = await read(path, wire.trace, signal, cursor, short ? undefined : reference);
        active();
        if (part) visible(access, part);
        return part;
      });
      active();
      if (!report) return;
      const { batch, legs } = report;
      return {
        ...report,
        legs: legs.map((leg) => ({
          ...leg,
          external: leg.external.map((row) => ({ ...row, lastEvent: row.lastEvent ?? "未知" })),
        })),
        batch: batch && {
          id: batch.id,
          entity: batch.entity,
          asOf: batch.asOf,
          zone: batch.zone,
          cursor: batch.summaryOnly
            ? `仅含批次摘要，${batch.findingCount} 项差异，请打开原批次核对。`
            : batch.cursors
                .map((row) => `${row.venue} / ${row.account} · ${row.cursor}`)
                .join("，") || "未知",
          checks: batch.checks.map((row) => ({
            code: row.code,
            state: state[row.state],
            label: `${row.count} 条`,
            reason: batch.summaryOnly
              ? "差异详情与来源游标请到原批次查阅。"
              : (batch.findings.find((item) => item.code === row.code)?.reason ??
                "本批次未记录具体差异"),
          })),
        },
      };
    },
  };
}
