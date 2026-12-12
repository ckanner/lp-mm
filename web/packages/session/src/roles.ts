export type Role = "customer" | "dealer" | "platform-reader" | "ops-reader" | "operator";

// The authentication layer supplies the role. A path or a query parameter is
// never a grant. Each application imports only its own rendering code.
export function platformView(role: Role | null) {
  if (role === "dealer" || role === "customer") return role;
  return role === "platform-reader" ? "readonly" : "denied";
}

export function operationsView(role: Role | null) {
  if (role === "operator") return "operations";
  return role === "ops-reader" ? "readonly" : "denied";
}
