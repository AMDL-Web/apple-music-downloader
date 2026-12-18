// An asynchronous decode can still resize on the calling thread. Transfer
// just the sized bitmap back so neither step holds up animation frames.
self.onmessage = async ({ data }) => {
  // The boot loader uses a separate, short-lived worker from this same
  // hashed resource. It receives no Go runtime, app state or shared memory.
  if (globalThis.WebAssembly?.Module && data instanceof WebAssembly.Module) {
    try {
      const gojs = Object.create(null);
      for (const {name} of WebAssembly.Module.imports(data)) {
        gojs[name] = () => { throw new Error("unexpected host call during compilation"); };
      }
      const instance = await WebAssembly.instantiate(data, {gojs});
      instance.exports.__amdlWarm();
      self.postMessage(true);
    } catch {
      self.postMessage(false);
    } finally {
      self.close();
    }
    return;
  }
  const { blob, options } = data;
  try {
    const bitmap = await createImageBitmap(blob, options);
    self.postMessage(bitmap, [bitmap]);
  } catch {
    self.postMessage(null);
  }
};
