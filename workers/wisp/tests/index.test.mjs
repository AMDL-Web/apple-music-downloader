import assert from "node:assert/strict";
import { registerHooks } from "node:module";
import test from "node:test";

let mockConnectImpl = () => {
	throw new Error("mockConnect not configured");
};
globalThis.__wispTestConnect = (...args) => mockConnectImpl(...args);

registerHooks({
	resolve(specifier, context, nextResolve) {
		if (specifier === "cloudflare:sockets") {
			return { url: "mock:cloudflare-sockets", shortCircuit: true };
		}
		if (specifier === "./destination" && context.parentURL?.endsWith("/workers/wisp/src/index.ts")) {
			return nextResolve("./destination.ts", context);
		}
		return nextResolve(specifier, context);
	},
	load(url, context, nextLoad) {
		if (url === "mock:cloudflare-sockets") {
			return {
				format: "module",
				shortCircuit: true,
				source: "export function connect(...args) { return globalThis.__wispTestConnect(...args); }",
			};
		}
		return nextLoad(url, context);
	},
});

const { default: worker } = await import("../src/index.ts");

function makeConnectFrame(streamId, host, port = 443) {
	const hostBytes = new TextEncoder().encode(host);
	const buf = new Uint8Array(5 + 3 + hostBytes.byteLength);
	const dv = new DataView(buf.buffer);
	dv.setUint8(0, 0x01);
	dv.setUint32(1, streamId, true);
	dv.setUint8(5, 0x01);
	dv.setUint16(6, port, true);
	buf.set(hostBytes, 8);
	return buf;
}

function makeDataFrame(streamId, bytes) {
	const buf = new Uint8Array(5 + bytes.byteLength);
	const dv = new DataView(buf.buffer);
	dv.setUint8(0, 0x02);
	dv.setUint32(1, streamId, true);
	buf.set(bytes, 5);
	return buf;
}

function makeCloseFrame(streamId, reason = 0x02) {
	const buf = new Uint8Array(6);
	const dv = new DataView(buf.buffer);
	dv.setUint8(0, 0x04);
	dv.setUint32(1, streamId, true);
	dv.setUint8(5, reason);
	return buf;
}

function parseFrame(raw) {
	const bytes = raw instanceof Uint8Array ? raw : new Uint8Array(raw);
	const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
	return {
		type: dv.getUint8(0),
		streamId: dv.getUint32(1, true),
		payload: bytes.subarray(5),
	};
}

async function openSession(connectFn) {
	mockConnectImpl = connectFn;
	const sent = [];
	const listeners = new Map();
	let wsClosed = false;
	let wsCloseCode = 0;

	const server = {
		binaryType: "",
		accept() {},
		send(data) {
			sent.push(parseFrame(data));
		},
		close(code = 1000) {
			wsClosed = true;
			wsCloseCode = code;
		},
		addEventListener(type, fn) {
			listeners.set(type, fn);
		},
	};
	function FakeWebSocketPair() {
		this[0] = {};
		this[1] = server;
	}
	class FakeWebSocketResponse {
		constructor(_body, init) {
			this.status = init.status;
			this.webSocket = init.webSocket;
		}
	}
	const origPair = globalThis.WebSocketPair;
	const origResponse = globalThis.Response;
	globalThis.WebSocketPair = FakeWebSocketPair;
	globalThis.Response = FakeWebSocketResponse;
	try {
		const res = await worker.fetch(
			new Request("https://wisp.amdl.dev/wisp/", { headers: { Upgrade: "websocket" } }),
		);
		assert.equal(res.status, 101);
	} finally {
		globalThis.WebSocketPair = origPair;
		globalThis.Response = origResponse;
	}
	return {
		sent,
		emitMessage: data => listeners.get("message")({ data }),
		emitClose: () => listeners.get("close")({}),
		isWSClosed: () => wsClosed,
		wsCloseCode: () => wsCloseCode,
	};
}

test("wisp worker enforces flow-control credits and prevents stream head-of-line blocking", async () => {
	const sockets = new Map();
	const session = await openSession(({ hostname }) => {
		let finishRead;
		const st = {
			hostname,
			writes: 0,
			closed: false,
			releaseWrite: null,
		};
		sockets.set(hostname, st);
		return {
			writable: {
				getWriter() {
					return {
						write() {
							st.writes += 1;
							if (hostname === "slow.apple.com") {
								return new Promise(resolve => {
									st.releaseWrite = resolve;
								});
							}
							return Promise.resolve();
						},
					};
				},
			},
			readable: {
				getReader() {
					return {
						read() {
							return new Promise(resolve => {
								finishRead = () => resolve({ done: true, value: undefined });
							});
						},
					};
				},
			},
			close() {
				st.closed = true;
				if (finishRead) finishRead();
			},
		};
	});

	try {
		// Stream 1 stalls TCP writes; Stream 2 is an independent stream.
		session.emitMessage(makeConnectFrame(1, "slow.apple.com"));
		session.emitMessage(makeConnectFrame(2, "fast.apple.com"));
		await new Promise(r => setTimeout(r, 10));

		// Flood stream 1 past INITIAL_BUFFER_SIZE (128) without waiting for CONTINUE.
		const chunk = new Uint8Array(64);
		for (let i = 0; i < 128 + 50; i++) {
			session.emitMessage(makeDataFrame(1, chunk));
		}
		// Stream 2 close MUST be processed immediately even though stream 1 write is still pending.
		session.emitMessage(makeCloseFrame(2));
		await new Promise(r => setTimeout(r, 20));

		const stream1Close = session.sent.find(f => f.type === 0x04 && f.streamId === 1);
		assert.ok(stream1Close, "expected server to close stream 1 on flow-control credit violation");
		assert.equal(sockets.get("slow.apple.com").closed, true, "stream 1 socket must be closed");
		assert.equal(sockets.get("fast.apple.com").closed, true, "stream 2 CLOSE must not be head-of-line blocked by stream 1");
	} finally {
		session.emitClose();
	}
});

test("wisp worker rejects malformed hostnames and oversized frames", async () => {
	let connected = 0;
	const session = await openSession(() => {
		connected += 1;
		throw new Error("should not connect");
	});

	try {
		session.emitMessage(makeConnectFrame(1, ".apple.com"));
		session.emitMessage(makeConnectFrame(2, "127.0.0.1?.apple.com"));
		await new Promise(r => setTimeout(r, 10));

		assert.equal(connected, 0);
		assert.equal(session.sent.filter(f => f.type === 0x04 && f.payload[0] === 0x47).length, 2);

		// Oversized frame > 64 KiB must close the WebSocket with 1009 (Message Too Big).
		session.emitMessage(makeDataFrame(1, new Uint8Array(128 * 1024)));
		await new Promise(r => setTimeout(r, 10));
		assert.equal(session.isWSClosed(), true, "expected oversized WS frame to close session");
		assert.equal(session.wsCloseCode(), 1009);
	} finally {
		session.emitClose();
	}
});

test("wisp worker bounds async Blob ingress queue and closes session on overflow", async () => {
	const session = await openSession(() => {
		throw new Error("should not connect");
	});
	try {
		const frame = makeCloseFrame(99);
		const blob = new Blob([frame]);
		for (let i = 0; i < 300; i++) {
			session.emitMessage(blob);
		}
		assert.equal(session.isWSClosed(), true, "expected Blob ingress queue overflow to close session");
		assert.equal(session.wsCloseCode(), 1008);
	} finally {
		session.emitClose();
	}
});
