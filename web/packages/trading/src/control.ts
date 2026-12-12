export type NodeState = "RUNNING" | "STOPPED" | "PENDING" | "UNKNOWN";
export type HaltPhase = "RUNNING" | "RECEIVED" | "STOPPING" | "STOPPED" | "UNKNOWN";
export type CommandState = Readonly<{
  commandId: string;
  revision: string;
  requestedAt: string;
  scope: "ALL";
  phase: HaltPhase;
  nodes: readonly { id: string; state: NodeState; at: string }[];
}>;
export interface HaltGateway {
  required: readonly string[];
  current(): CommandState;
  halt(commandId: string): Promise<CommandState>;
  inspect(commandId: string, signal: AbortSignal): Promise<CommandState>;
}

// The server declares the scope. A partial or malformed acknowledgement must
// never turn into either "all stopped" or permission to send.
export function phaseOf(control: CommandState, required: readonly string[]): HaltPhase {
  const ids = new Set(control.nodes.map((node) => node.id));
  if (
    !ids.size ||
    ids.size !== control.nodes.length ||
    ids.size !== required.length ||
    !required.every((id) => ids.has(id)) ||
    new Set(required).size !== required.length
  )
    return "UNKNOWN";
  if (control.phase === "RUNNING") {
    return !control.commandId && control.nodes.every((node) => node.state === "RUNNING")
      ? "RUNNING"
      : "UNKNOWN";
  }
  if (!control.commandId || control.nodes.some((node) => node.state === "UNKNOWN"))
    return "UNKNOWN";
  if (control.phase === "STOPPED") {
    return control.nodes.every(
      (node) => node.state === "STOPPED" && Date.parse(node.at) >= Date.parse(control.requestedAt),
    )
      ? "STOPPED"
      : "UNKNOWN";
  }
  return control.phase;
}

export function acceptControl(current: CommandState, next: CommandState) {
  if (
    !current.commandId ||
    current.commandId !== next.commandId ||
    BigInt(next.revision) < BigInt(current.revision) ||
    next.phase === "RUNNING"
  )
    return false;
  return true;
}
