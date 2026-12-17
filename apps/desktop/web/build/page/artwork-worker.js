// An asynchronous decode can still resize on the calling thread. Transfer
// just the sized bitmap back so neither step holds up animation frames.
self.onmessage = async ({ data: { blob, options } }) => {
  try {
    const bitmap = await createImageBitmap(blob, options);
    self.postMessage(bitmap, [bitmap]);
  } catch {
    self.postMessage(null);
  }
};
