import { join } from "node:path";
import { launch } from "./site-server.mjs";

export const server = launch(
  process.argv.slice(2),
  process.env,
  join(import.meta.dirname, "../artifacts/sites"),
);
