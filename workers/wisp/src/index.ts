import { connect } from "cloudflare:sockets";

const INITIAL_BUFFER_SIZE = 128;
const MAX_CONCURRENT_STREAMS = 24;
const CONNECT_BURST = 30;
const CONNECT_REFILL_PER_SEC = 5;
const STREAM_IDLE_TIMEOUT_MS = 120_000;

const PACKET_CONNECT = 0x01;
const PACKET_DATA = 0x02;
const PACKET_CONTINUE = 0x03;
const PACKET_CLOSE = 0x04;

const STREAM_TYPE_TCP = 0x01;

const CLOSE_VOLUNTARY = 0x02;
const CLOSE_UNEXPECTED = 0x03;
const CLOSE_INVALID = 0x41;
const CLOSE_UNREACHABLE = 0x42;
const CLOSE_TIMEOUT = 0x43;
const CLOSE_BLOCKED = 0x47;

const ALLOWED_SUFFIXES = [".apple.com", ".mzstatic.com"];
const ALLOWED_PATHS = new Set(["/", "/wisp", "/wisp/"]);

function isAllowed(host: string, port: number): boolean {
	if (port !== 443) return false;
	const h = host.trim().toLowerCase();
	if (!h || h.length > 253 || /[\s/@:]/.test(h)) return false;
	return ALLOWED_SUFFIXES.some((s) => h.endsWith(s));
}

function packet(type: number, streamId: number, payload: Uint8Array): Uint8Array {
	const out = new Uint8Array(5 + payload.byteLength);
	const dv = new DataView(out.buffer);
	dv.setUint8(0, type);
	dv.setUint32(1, streamId >>> 0, true);
	out.set(payload, 5);
	return out;
}

function continuePacket(streamId: number, credits: number): Uint8Array {
	const p = new Uint8Array(4);
	new DataView(p.buffer).setUint32(0, credits >>> 0, true);
	return packet(PACKET_CONTINUE, streamId, p);
}

async function toBytes(data: unknown): Promise<Uint8Array | null> {
	if (data instanceof ArrayBuffer) return new Uint8Array(data);
	if (ArrayBuffer.isView(data)) {
		return new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
	}
	if (data instanceof Blob) {
		return new Uint8Array(await data.arrayBuffer());
	}
	return null;
}

interface ActiveStream {
	writer: WritableStreamDefaultWriter<Uint8Array>;
	touch: () => void;
	close: () => void;
	credits: number;
}

export default {
	async fetch(request: Request): Promise<Response> {
		const url = new URL(request.url);
		if (!ALLOWED_PATHS.has(url.pathname)) {
			return new Response("Not Found\n", { status: 404 });
		}
		if (request.method !== "GET" && request.method !== "HEAD") {
			return new Response("Method Not Allowed\n", { status: 405 });
		}

		if (request.headers.get("Upgrade")?.toLowerCase() !== "websocket") {
			return new Response("Wisp v1 zero-knowledge Apple TCP relay\n", {
				status: 200,
				headers: {
					"content-type": "text/plain; charset=utf-8",
					"access-control-allow-origin": "*",
				},
			});
		}

		const pair = new WebSocketPair();
		const [client, server] = Object.values(pair) as [WebSocket, WebSocket];
		server.binaryType = "arraybuffer";
		server.accept();

		const safeSend = (data: Uint8Array): boolean => {
			try {
				server.send(data);
				return true;
			} catch {
				return false;
			}
		};

		safeSend(continuePacket(0, INITIAL_BUFFER_SIZE));

		const streams = new Map<number, ActiveStream>();
		let connectTokens = CONNECT_BURST;
		let lastRefillMs = Date.now();

		const consumeConnectToken = (): boolean => {
			const now = Date.now();
			const elapsedSec = Math.max(0, (now - lastRefillMs) / 1000);
			connectTokens = Math.min(
				CONNECT_BURST,
				connectTokens + elapsedSec * CONNECT_REFILL_PER_SEC,
			);
			lastRefillMs = now;
			if (connectTokens < 1) return false;
			connectTokens -= 1;
			return true;
		};

		const closeAll = () => {
			for (const st of streams.values()) {
				st.close();
			}
			streams.clear();
		};

		const handleFrame = async (raw: unknown) => {
			const bytes = await toBytes(raw);
			if (!bytes || bytes.byteLength < 5) return;

			const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
			const type = dv.getUint8(0);
			const streamId = dv.getUint32(1, true);
			const payload = bytes.subarray(5);

			if (type === PACKET_CONNECT) {
				if (payload.byteLength < 4 || streams.has(streamId)) {
					safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_INVALID])));
					return;
				}
				const streamType = payload[0];
				const port = new DataView(
					payload.buffer,
					payload.byteOffset,
					payload.byteLength,
				).getUint16(1, true);
				const host = new TextDecoder().decode(payload.subarray(3));

				if (streamType !== STREAM_TYPE_TCP) {
					safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_INVALID])));
					return;
				}
				if (
					!isAllowed(host, port) ||
					streams.size >= MAX_CONCURRENT_STREAMS ||
					!consumeConnectToken()
				) {
					safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_BLOCKED])));
					return;
				}

				try {
					const sock = connect({ hostname: host, port });
					const writer = sock.writable.getWriter();
					let idleTimer: ReturnType<typeof setTimeout> | undefined;

					const closeSocket = () => {
						if (idleTimer !== undefined) {
							clearTimeout(idleTimer);
							idleTimer = undefined;
						}
						try {
							sock.close();
						} catch {
							// ignore close errors
						}
					};

					const touch = () => {
						if (idleTimer !== undefined) clearTimeout(idleTimer);
						idleTimer = setTimeout(() => {
							if (streams.delete(streamId)) {
								safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_TIMEOUT])));
								closeSocket();
							}
						}, STREAM_IDLE_TIMEOUT_MS);
					};

					const active: ActiveStream = {
						writer,
						touch,
						close: closeSocket,
						credits: INITIAL_BUFFER_SIZE,
					};
					streams.set(streamId, active);
					touch();

					void (async () => {
						const reader = sock.readable.getReader();
						try {
							for (;;) {
								const { value, done } = await reader.read();
								if (done) break;
								if (value && value.byteLength > 0) {
									touch();
									if (!safeSend(packet(PACKET_DATA, streamId, value))) {
										break;
									}
								}
							}
						} catch {
							// ignore read errors
						} finally {
							if (streams.delete(streamId)) {
								safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_VOLUNTARY])));
							}
							active.close();
						}
					})();
				} catch {
					safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_UNREACHABLE])));
				}
				return;
			}

			if (type === PACKET_DATA) {
				const st = streams.get(streamId);
				if (!st) return;
				st.touch();
				try {
					await st.writer.write(payload);
				} catch {
					if (streams.delete(streamId)) {
						st.close();
						safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_UNEXPECTED])));
					}
					return;
				}
				st.credits -= 1;
				if (st.credits <= INITIAL_BUFFER_SIZE / 2) {
					st.credits = INITIAL_BUFFER_SIZE;
					safeSend(continuePacket(streamId, st.credits));
				}
				return;
			}

			if (type === PACKET_CLOSE) {
				const st = streams.get(streamId);
				if (st) {
					streams.delete(streamId);
					st.close();
				}
			}
		};

		// Serialize message handling so Blob -> ArrayBuffer conversion never reorders frames.
		let queue: Promise<void> = Promise.resolve();
		server.addEventListener("message", (ev: MessageEvent) => {
			queue = queue.then(() => handleFrame(ev.data)).catch(() => {});
		});

		server.addEventListener("close", closeAll);
		server.addEventListener("error", closeAll);

		return new Response(null, { status: 101, webSocket: client });
	},
} satisfies ExportedHandler;
