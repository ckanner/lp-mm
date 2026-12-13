import sample from "./fixtures/operations.json" with { type: "json" };

export function receipt(
  kind: "user" | "change" | "record" | "reverse" | "follow" | "allocate" | "review",
  operationId: string,
  allocationAmount = sample.allocation.amount,
) {
  if (kind === "user")
    return {
      ...sample.userChanged,
      operationId,
      audit: { ...sample.userChanged.audit, operationId },
    };
  const audit =
    kind === "change"
      ? sample.changed.audit
      : kind === "follow"
        ? sample.followed.audit
        : kind === "review"
          ? sample.reviewed.audit
          : kind === "allocate"
            ? sample.allocated.audit
            : sample.posted.audit;
  const header = {
    operationId,
    audit: { ...audit, operationId, kind: kind === "reverse" ? "CASH_REVERSE" : audit.kind },
  };
  switch (kind) {
    case "change":
      return { ...sample.changed, ...header };
    case "allocate":
      return {
        ...sample.allocated,
        ...header,
        current: {
          ...sample.obligation,
          allocations: sample.obligation.allocations.map((row) => ({
            ...row,
            operationId,
            amount: allocationAmount,
          })),
        },
      };
    case "review":
      return { ...sample.reviewed, ...header };
    case "follow":
      return {
        ...sample.followed,
        ...header,
        finding: {
          ...sample.followed.finding,
          notes: sample.followed.finding.notes.map((row) => ({ ...row, operationId })),
        },
      };
    case "record":
      return {
        ...sample.posted,
        ...header,
        audit: { ...header.audit, currency: sample.posted.journal.asset, version: "1" },
        journal: { ...sample.posted.journal, operationId },
      };
    case "reverse": {
      const original = sample.posted.journal;
      return {
        ...sample.posted,
        operationId,
        audit: {
          ...header.audit,
          resourceId: original.id,
          version: "2",
          currency: original.asset,
          oldValue: original.amount,
          newValue: "0",
        },
        journal: {
          ...original,
          id: "J-CASH-84",
          operationId,
          reverses: original.id,
          proof: sample.reversal.proof,
          debit: original.credit,
          credit: original.debit,
        },
      };
    }
  }
}

export function reviewOutcome(status: string, operationId = sample.reviewed.operationId) {
  const source = sample.reviewed;
  const state = status === "ACK" || status === "DUPLICATE" ? "OPEN" : "UNVERIFIED";
  // Only APPLIED adds a fill. A later read can already show a newer report.
  const current = {
    ...source.current,
    state,
    reason: status,
    confirmed: status === "ACK" ? "0" : "0.04",
    held: status === "ACK" ? "0.10" : "0.06",
    fills: status === "ACK" ? [] : sample.reviewCase.fills,
  };
  return {
    ...source,
    status,
    operationId,
    current,
    audit: { ...source.audit, operationId, newValue: state },
  };
}
