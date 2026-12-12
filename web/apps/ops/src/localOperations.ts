import {
  type Amendment,
  type Catalogue,
  type ConfigGateway,
  display,
  type Identity,
  type Reply,
  type Resource,
  validate,
  validReason,
} from "@lpmm/operations/configuration";
import { operationsView } from "@lpmm/session/roles";
import { catalogueSeed } from "./directory";

export type Scenario = "normal" | "concurrent" | "lost" | "revoked";
const increment = (revision: string) => String(BigInt(revision) + 1n);

// Isolated review service. Authority and actor come from the fixture session,
// never from a change command. Real writes must repeat all checks in one transaction.
export function localOperations(identity: Identity, consume: () => void) {
  let current: Catalogue = catalogueSeed;
  let revoked = false;
  let next: Scenario = "normal";
  const remembered = new Map<string, { command: Amendment; reply: Reply }>();
  function apply(row: Resource, change: Amendment, actor: string) {
    const revision = increment(current.revision);
    const version = increment(row.version);
    const at = new Date(Date.parse(current.asOf) + 1000).toISOString();
    const replacement = { ...row, value: change.value, version };
    current = {
      revision,
      asOf: at,
      items: current.items.map((item) => (item.id === row.id ? replacement : item)),
      audit: [
        {
          section: row.section,
          operationId: change.operationId,
          resourceId: row.id,
          label: `${row.name} · ${row.field}`,
          oldValue: display(row),
          newValue: display(replacement),
          version,
          actor,
          effectiveAt: at,
          reason: change.reason.trim(),
        },
        ...current.audit,
      ],
    };
  }
  const gateway: ConfigGateway = {
    async save(command) {
      const { operationId, resourceId } = command;
      const row = current.items.find((item) => item.id === resourceId);
      const scenario = next;
      next = "normal";
      consume();
      if (scenario === "revoked") revoked = true;
      if (
        revoked ||
        operationsView(identity.role) !== "operations" ||
        !row ||
        !identity.write.includes(row.id)
      )
        return { operationId, result: { status: "denied" } };
      if (!/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(operationId))
        return { operationId, result: { status: "invalid" } };
      const memo = remembered.get(operationId);
      if (memo)
        return memo.command.resourceId === resourceId &&
          memo.command.value === command.value &&
          memo.command.reason === command.reason &&
          memo.command.expectedVersion === command.expectedVersion
          ? memo.reply
          : { operationId, result: { status: "invalid" } };
      if (row.version !== command.expectedVersion)
        return { operationId, result: { status: "conflict", current } };
      if (!validReason(command.reason) || validate(row, command.value))
        return { operationId, result: { status: "invalid" } };
      if (scenario === "concurrent") {
        const rivalValue =
          row.rules.kind === "number"
            ? row.rules.scale === 0
              ? row.value === "85"
                ? "80"
                : "85"
              : row.value === "2200000.00"
                ? "2100000.00"
                : "2200000.00"
            : command.value;
        apply(
          row,
          {
            ...command,
            value: rivalValue,
            operationId: crypto.randomUUID(),
            reason: "另一位操作员先行复核",
          },
          "运营员 02",
        );
        return { operationId, result: { status: "conflict", current } };
      }
      apply(row, command, identity.principal);
      const reply: Reply = { operationId, result: { status: "saved", current } };
      remembered.set(operationId, { command, reply });
      if (scenario === "lost") throw Error("本地模拟回执中断");
      return reply;
    },
    async lookup(id) {
      const entry = remembered.get(id);
      if (revoked) return { operationId: id, result: { status: "denied" } };
      return entry?.reply;
    },
  };
  return {
    gateway,
    snapshot: () => current,
    active: () => !revoked,
    scenario: (scenario: Scenario) => {
      next = scenario;
    },
  };
}
