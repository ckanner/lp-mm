import { type ReactNode, StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./theme.css";

export function mount(app: ReactNode) {
  const container = document.getElementById("root");
  if (!container) throw new Error("缺少入口容器");
  createRoot(container).render(<StrictMode>{app}</StrictMode>);
}
