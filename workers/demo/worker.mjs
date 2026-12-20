import { DurableObject } from "cloudflare:workers";
import { serveBuild, unavailable } from "./router.mjs";

// Preserve the previously deployed namespace until explicitly retired.
// No binding, calls, routes or storage access.
export class CatalogBudget extends DurableObject {}

export default {
  async fetch(request, env, ctx) {
    if (!["GET", "HEAD"].includes(request.method)) return unavailable(405);
    try {
      return await serveBuild(request, env.BUILDS, caches.default, ctx);
    } catch (error) {
      console.error("Demo asset unavailable", error.name, error.message);
      return unavailable(502);
    }
  },
};
