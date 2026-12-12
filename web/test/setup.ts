import "@testing-library/jest-dom/vitest";
import { cleanup, configure } from "@testing-library/react";
import { afterEach } from "vitest";

// Lazy screen modules may still be transforming on a cold CI worker.
// Wait for the actual role in the DOM. Trading deadlines use injected clocks.
configure({ asyncUtilTimeout: 4000 });
afterEach(cleanup);
