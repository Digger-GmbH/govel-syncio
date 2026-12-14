import assert from "node:assert/strict";
import test from "node:test";
import { pathToFileURL } from "node:url";

function installDom({ meta = "", intra = "" } = {}) {
  const calls = [];
  globalThis.document = {
    querySelector(sel) {
      if (sel === 'meta[name="csrf-token"]' && meta) return { content: meta };
      return null;
    },
  };
  globalThis.window = {};
  globalThis.DOMParser = class {
    parseFromString(html) {
      const match = String(html).match(/content="([^"]+)"/);
      return {
        querySelector(sel) {
          if (sel === 'meta[name="csrf-token"]' && match) return { content: match[1] };
          return null;
        },
      };
    }
  };
  globalThis.fetch = async (url, opts) => {
    calls.push({ url: String(url), opts });
    if (String(url) === "/intra/") {
      return { ok: true, text: async () => intra };
    }
    return {
      ok: false,
      status: 400,
      statusText: "Bad Request",
      text: async () => "Bad Request\n",
    };
  };
  return calls;
}

test("connection save sends the intra CSRF token and shows a plain-text body", async () => {
  const calls = installDom({
    intra: '<html><head><meta name="csrf-token" content="host-token"></head></html>',
  });
  const { createApi } = await import(
    pathToFileURL(new URL("./api.js", import.meta.url).pathname).href + "?case=intra"
  );
  const api = createApi("/plugins/govelSyncio");
  await assert.rejects(
    () => api.upsertConnection({ name: "FFHead", source_shop_id: "src", destination_shop_ids: [] }),
    (err) => err instanceof Error && err.message === "Bad Request"
  );
  const intra = calls.find((c) => c.url === "/intra/");
  assert.ok(intra, "expected a fetch of /intra/");
  const post = calls.find((c) => String(c.url).endsWith("/api/connections"));
  assert.equal(post.opts.method, "POST");
  assert.equal(post.opts.headers["X-CSRF-Token"], "host-token");
  assert.equal(JSON.parse(post.opts.body).destination_shop_ids.length, 0);
});

test("a token already on the page is sent and /intra/ is not fetched", async () => {
  const calls = installDom({ meta: "page-token" });
  const { createApi } = await import(
    pathToFileURL(new URL("./api.js", import.meta.url).pathname).href + "?case=page"
  );
  const api = createApi("/plugins/govelSyncio");
  await assert.rejects(() => api.listConnections(), /Bad Request/);
  assert.equal(calls.some((c) => c.url === "/intra/"), false);
  const get = calls.find((c) => String(c.url).endsWith("/api/connections"));
  assert.equal(get.opts.headers["X-CSRF-Token"], "page-token");
});
