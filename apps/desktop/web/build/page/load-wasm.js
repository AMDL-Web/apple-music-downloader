// The console and the standalone app both instantiate the download as it
// streams. Keep the byte count out of the DOM until a frame can show it.
async function loadAMDLWasm(go, wasmFile, rawSize) {
  const response = await fetch(wasmFile);
  if (!response.ok) throw new Error("HTTP " + response.status + " loading " + wasmFile);

  const fill = document.getElementById("boot-fill");
  const detail = document.getElementById("boot-detail");
  const headers = new Headers(response.headers);
  // Fetch exposes decoded bytes, while Content-Length may be compressed.
  if (headers.has("Content-Encoding")) {
    headers.delete("Content-Encoding");
    headers.delete("Content-Length");
  }
  const total = Number(headers.get("Content-Length")) || rawSize;
  let loaded = 0;
  let frame = null;
  function formatMB(bytes) {
    return (bytes / 1048576).toFixed(1) + " MB";
  }
  function progress() {
    frame = null;
    if (fill && total > 0) fill.style.transform = "scaleX(" + Math.min(1, loaded / total) + ")";
    if (detail) detail.textContent = formatMB(loaded) + (total > 0 ? " / " + formatMB(total) : "");
  }
  function cancelProgress() {
    if (frame !== null) cancelAnimationFrame(frame);
    frame = null;
  }

  let module = response;
  if (response.body && typeof TransformStream !== "undefined") {
    const stream = response.body.pipeThrough(new TransformStream({
      transform(chunk, controller) {
        loaded += chunk.byteLength;
        if (frame === null) frame = requestAnimationFrame(progress);
        controller.enqueue(chunk);
      },
      flush() {
        cancelProgress();
        if (fill) fill.style.transform = "scaleX(1)";
        if (detail) detail.textContent = "Starting…";
      },
    }));
    headers.set("Content-Type", "application/wasm");
    module = new Response(stream, { headers });
  }
  try {
    const result = typeof WebAssembly.instantiateStreaming === "function"
      ? await WebAssembly.instantiateStreaming(module, go.importObject)
      : await WebAssembly.instantiate(await module.arrayBuffer(), go.importObject);
    prepareAMDLCode(result);
    return result;
  } finally {
    cancelProgress();
  }
}

// Chromium lazily compiles many functions during the first click even
// after instantiateStreaming. Clones of this module can share compiled
// code. Never wait for compilation or give the worker the running app.
function prepareAMDLCode({ instance, module }) {
  if (!instance.exports.__amdlWarm || typeof Worker !== "function") return;
  // A second instance briefly needs its own linear memory.
  if (navigator.hardwareConcurrency < 4 || navigator.deviceMemory < 4) return;
  const url = document.querySelector('meta[name="amdl-artwork-worker"]')?.content;
  if (!url) return;
  let worker, timer;
  function finish(ok) {
    if (!worker) return;
    clearTimeout(timer);
    worker.terminate();
    worker = null;
    performance.mark?.(ok ? "wasm.warmdone" : "wasm.warmfailed");
  }
  try {
    worker = new Worker(url);
    worker.onmessage = event => finish(event.data === true);
    worker.onerror = worker.onmessageerror = () => finish(false);
    timer = setTimeout(() => finish(false), 5000);
    performance.mark?.("wasm.warmstart");
    worker.postMessage(module);
  } catch {
    finish(false);
  }
}
