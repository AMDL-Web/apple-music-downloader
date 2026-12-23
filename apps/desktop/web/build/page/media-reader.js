// Never return a Fetch read result or even a subarray to syscall/js: Go's
// handle table would keep the entire backing buffer live until Go GC.
globalThis.AMDLMediaReader = class {
  constructor(stream) {
    this.reader = stream.getReader();
    this.chunk = null;
    this.offset = 0;
    this.closed = false;
  }

  async fill() {
    for (;;) {
      const { done, value } = await this.reader.read();
      if (done || this.closed) return false;
      if (!value.length) continue;
      this.chunk = value;
      return true;
    }
  }

  copy(dst, want) {
    if (!this.chunk) return 0;
    const n = Math.min(want, dst.length, this.chunk.length - this.offset);
    dst.set(this.chunk.subarray(this.offset, this.offset + n));
    this.offset += n;
    if (this.offset === this.chunk.length) {
      this.chunk = null;
      this.offset = 0;
    }
    return n;
  }

  cancel() {
    this.closed = true;
    this.chunk = null;
    return this.reader.cancel();
  }
};
