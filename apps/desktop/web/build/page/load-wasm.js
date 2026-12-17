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
    if (typeof WebAssembly.instantiateStreaming === "function") {
      return await WebAssembly.instantiateStreaming(module, go.importObject);
    }
    return await WebAssembly.instantiate(await module.arrayBuffer(), go.importObject);
  } finally {
    cancelProgress();
  }
}
