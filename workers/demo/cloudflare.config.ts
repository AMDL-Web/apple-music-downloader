import { bindings, defineConfig, exports } from "cf/config";
import * as entrypoint from "./worker.mjs" with { type: "cf-worker" };

const name = "amdl-demo";
export default defineConfig({
  worker: {
    name,
    entrypoint,
    compatibilityDate: "2026-11-04",
    domains: ["demo.amdl.dev"],
    workersDev: false,
    previewUrls: false,
    exports: {
      CatalogBudget: exports.durableObject({ storage: "sqlite" }),
    },
    env: {
      BUILDS: bindings.r2({ name: "amdl-demo-builds" }),
    },
  },
});
