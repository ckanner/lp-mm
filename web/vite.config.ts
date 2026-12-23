import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";
import { brand } from "./packages/contracts/gen/wallet_spec.ts";

export default defineConfig(({ mode }) => {
  const demo = mode.startsWith("demo-");
  return {
    plugins: [
      react(),
      {
        name: "shared-brand",
        transformIndexHtml: (html) => html.replaceAll("%BRAND%", brand.name),
      },
      demo && {
        name: "isolated-review-entry",
        transformIndexHtml: {
          order: "pre",
          handler: (html) => html.replace("/src/live.tsx", "/src/main.tsx"),
        },
      },
    ],
    build: {
      ...(demo ? { outDir: `../../artifacts/${mode}`, emptyOutDir: true } : {}),
      target: "es2023",
      manifest: true,
      rolldownOptions: {
        output: {
          codeSplitting: {
            groups: [{ name: "react", test: /node_modules\/(react|react-dom|scheduler)\// }],
          },
        },
      },
    },
  };
});
