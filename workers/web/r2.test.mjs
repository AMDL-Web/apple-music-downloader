import assert from "node:assert/strict";
import test from "node:test";
import { purgeCache, r2 } from "./r2.mjs";

const CF_INTERNAL_500 = `\n${JSON.stringify({
  error: {
    kind: "api",
    message: "We encountered an internal error. Please try again.",
    status: 500,
    errors: [{ code: 10001, message: "We encountered an internal error. Please try again." }],
    messages: [],
  },
})}\n`;

const CF_DELETE_MISSING_200 = `\n${JSON.stringify({
  error: {
    kind: "api",
    message: "The specified key does not exist.",
    status: 200,
    errors: [{ code: 10007, message: "The specified key does not exist." }],
    messages: [],
  },
})}\n`;

test("r2 delete retries transient Cloudflare API 500 internal error and succeeds", () => {
  let calls = 0;
  const delays = [];
  const spawn = () => {
    calls++;
    if (calls === 1) return { status: 1, stderr: CF_INTERNAL_500 };
    return { status: 0, stdout: "" };
  };

  const out = r2(spawn, "amdl-demo-builds", "delete", "v1/abc/wasm_exec.js", undefined, {
    sleep: ms => delays.push(ms),
  });
  assert.equal(out, "");
  assert.equal(calls, 2);
  assert.deepEqual(delays, [1000]);
});

test("r2 delete treats Cloudflare status 200 + code 10007 as already deleted", () => {
  let calls = 0;
  const delays = [];
  const spawn = () => {
    calls++;
    return { status: 1, stderr: CF_DELETE_MISSING_200 };
  };

  const out = r2(spawn, "amdl-demo-builds", "delete", "v1/abc/amdl-app.wasm.br", undefined, {
    sleep: ms => delays.push(ms),
  });
  assert.equal(out, null);
  assert.equal(calls, 1);
  assert.deepEqual(delays, []);
});

test("r2 delete treats 404/10007 or 200/10007 after a 500 retry as already deleted", () => {
  for (const missingStderr of [
    JSON.stringify({ error: { kind: "api", status: 404, errors: [{ code: 10007 }] } }),
    CF_DELETE_MISSING_200,
  ]) {
    let calls = 0;
    const spawn = () => {
      calls++;
      if (calls === 1) return { status: 1, stderr: CF_INTERNAL_500 };
      return { status: 1, stderr: missingStderr };
    };

    const out = r2(spawn, "amdl-demo-builds", "delete", "v1/abc/wasm_exec.js", undefined, {
      sleep: () => {},
    });
    assert.equal(out, null);
    assert.equal(calls, 2);
  }
});

test("r2 get still requires HTTP 404 + code 10007 to report a missing object", () => {
  let calls = 0;
  assert.throws(
    () => r2(() => {
      calls++;
      return { status: 1, stderr: CF_DELETE_MISSING_200 };
    }, "amdl-demo-builds", "get", "v1/index.json", undefined, {
      sleep: () => {},
    }),
    /cf get v1\/index\.json failed:/,
  );
  assert.equal(calls, 1);
});

test("r2 retries 429, 502/503/504, and transport errors with bounded backoff", () => {
  const retryableErrors = [
    JSON.stringify({ error: { kind: "api", status: 429, message: "Too Many Requests" } }),
    JSON.stringify({ error: { kind: "api", status: 502, message: "Bad Gateway" } }),
    JSON.stringify({ error: { kind: "api", status: 503, message: "Service Unavailable" } }),
    "504 Gateway Timeout",
    "TypeError: fetch failed (ECONNRESET)",
    `(node:123) DeprecationWarning: noisy line\n${CF_INTERNAL_500.trim()}`,
  ];

  for (const stderr of retryableErrors) {
    let calls = 0;
    const delays = [];
    const spawn = () => {
      calls++;
      if (calls < 3) return { status: 1, stderr };
      return { status: 0, stdout: "ok" };
    };
    const out = r2(spawn, "amdl-demo-builds", "get", "v1/index.json", undefined, {
      sleep: ms => delays.push(ms),
    });
    assert.equal(out, "ok");
    assert.equal(calls, 3);
    assert.deepEqual(delays, [1000, 2000]);
  }
});

test("r2 stops after exhausting retries on persistent 500 and surfaces the error", () => {
  let calls = 0;
  const delays = [];
  const spawn = () => {
    calls++;
    return { status: 1, stderr: CF_INTERNAL_500 };
  };

  assert.throws(
    () => r2(spawn, "amdl-demo-builds", "delete", "v1/abc/index.html", undefined, {
      sleep: ms => delays.push(ms),
    }),
    /cf delete v1\/abc\/index\.html failed:[\s\S]*"status":500/,
  );
  assert.equal(calls, 4);
  assert.deepEqual(delays, [1000, 2000, 4000]);
});

test("r2 does not retry non-retryable 4xx API errors", () => {
  for (const stderr of [
    JSON.stringify({ error: { kind: "api", status: 400, message: "Bad Request" } }),
    JSON.stringify({ error: { kind: "api", status: 401, message: "Unauthorized" } }),
    JSON.stringify({ error: { kind: "api", status: 403, message: "Forbidden" } }),
    JSON.stringify({ error: { kind: "api", status: 404, errors: [{ code: 10006 }] } }),
  ]) {
    let calls = 0;
    const delays = [];
    assert.throws(
      () => r2(() => {
        calls++;
        return { status: 1, stderr };
      }, "amdl-demo-builds", "put", "v1/index.json", "/tmp/index.json", {
        sleep: ms => delays.push(ms),
      }),
      /cf put v1\/index\.json failed:/,
    );
    assert.equal(calls, 1);
    assert.deepEqual(delays, []);
  }
});

test("purgeCache retries transient Cloudflare API 503 error", () => {
  let calls = 0;
  const delays = [];
  const spawn = () => {
    calls++;
    if (calls === 1) {
      return {
        status: 1,
        stderr: JSON.stringify({ error: { kind: "api", status: 503, message: "Service Unavailable" } }),
      };
    }
    return { status: 0, stdout: '{"id":"zone"}' };
  };

  purgeCache(spawn, ["https://demo.amdl.dev/"], "demo.amdl.dev", {
    sleep: ms => delays.push(ms),
  });
  assert.equal(calls, 2);
  assert.deepEqual(delays, [1000]);
});
