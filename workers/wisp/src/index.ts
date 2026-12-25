import { connect } from "cloudflare:sockets";
import { isAllowed } from "./destination";

const INITIAL_BUFFER_SIZE = 128;
const CONTINUE_THRESHOLD = INITIAL_BUFFER_SIZE / 2;
const MAX_CONCURRENT_STREAMS = 24;
const CONNECT_BURST = 30;
const CONNECT_REFILL_PER_SEC = 5;
const STREAM_IDLE_TIMEOUT_MS = 120_000;
const MAX_FRAME_PAYLOAD_BYTES = 64 * 1024;
const MAX_FRAME_BYTES = 5 + MAX_FRAME_PAYLOAD_BYTES;
const MAX_INGRESS_FRAMES = 256;
const MAX_INGRESS_BYTES = 4 * 1024 * 1024;
const MAX_STREAM_QUEUED_BYTES = 2 * 1024 * 1024;
const MAX_SESSION_QUEUED_BYTES = 4 * 1024 * 1024;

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

const ALLOWED_PATHS = new Set(["/", "/wisp", "/wisp/"]);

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

function rawFrameByteLength(data: unknown): number {
	if (data instanceof ArrayBuffer) return data.byteLength;
	if (ArrayBuffer.isView(data)) return data.byteLength;
	if (typeof Blob !== "undefined" && data instanceof Blob) return data.size;
	return -1;
}

function syncBytes(data: unknown): Uint8Array | null {
	if (data instanceof ArrayBuffer) return new Uint8Array(data);
	if (ArrayBuffer.isView(data)) {
		return new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
	}
	return null;
}

async function toBytes(data: unknown): Promise<Uint8Array | null> {
	const direct = syncBytes(data);
	if (direct) return direct;
	if (typeof Blob !== "undefined" && data instanceof Blob) {
		return new Uint8Array(await data.arrayBuffer());
	}
	return null;
}

interface ActiveStream {
	writer: WritableStreamDefaultWriter<Uint8Array>;
	touch: () => void;
	close: () => void;
	credits: number;
	drained: number;
	writeQueue: Uint8Array[];
	writeHead: number;
	queuedBytes: number;
	draining: boolean;
	closed: boolean;
}

interface QueuedFrame {
	data: unknown;
	size: number;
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
		let totalQueuedBytes = 0;
		let sessionClosed = false;

		const ingressQueue: QueuedFrame[] = [];
		let ingressHead = 0;
		let ingressBytes = 0;
		let drainingIngress = false;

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

		const releaseStreamBuffers = (st: ActiveStream) => {
			totalQueuedBytes = Math.max(0, totalQueuedBytes - st.queuedBytes);
			st.queuedBytes = 0;
			st.writeQueue.length = 0;
			st.writeHead = 0;
		};

		const terminateStream = (streamId: number, st: ActiveStream, closeReason?: number): boolean => {
			const isCurrent = streams.get(streamId) === st;
			if (isCurrent) {
				streams.delete(streamId);
			}
			const wasClosed = st.closed;
			st.closed = true;
			releaseStreamBuffers(st);
			st.close();
			if (isCurrent && !wasClosed && closeReason !== undefined) {
				safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([closeReason])));
			}
			return isCurrent && !wasClosed;
		};

		const closeAll = () => {
			sessionClosed = true;
			ingressQueue.length = 0;
			ingressHead = 0;
			ingressBytes = 0;
			for (const st of streams.values()) {
				st.closed = true;
				releaseStreamBuffers(st);
				st.close();
			}
			streams.clear();
			totalQueuedBytes = 0;
		};

		const abortSession = (code: number, reason: string) => {
			closeAll();
			try {
				server.close(code, reason);
			} catch {
				// ignore close errors
			}
		};

		const drainStream = async (streamId: number, st: ActiveStream) => {
			st.draining = true;
			try {
				while (!st.closed && !sessionClosed && streams.get(streamId) === st && st.writeHead < st.writeQueue.length) {
					const chunk = st.writeQueue[st.writeHead];
					st.writeQueue[st.writeHead] = undefined as unknown as Uint8Array;
					st.writeHead += 1;
					if (st.writeHead === st.writeQueue.length) {
						st.writeQueue.length = 0;
						st.writeHead = 0;
					} else if (st.writeHead >= 32 && st.writeHead * 2 >= st.writeQueue.length) {
						st.writeQueue = st.writeQueue.slice(st.writeHead);
						st.writeHead = 0;
					}
					st.queuedBytes = Math.max(0, st.queuedBytes - chunk.byteLength);
					totalQueuedBytes = Math.max(0, totalQueuedBytes - chunk.byteLength);

					try {
						await st.writer.write(chunk);
					} catch {
						terminateStream(streamId, st, CLOSE_UNEXPECTED);
						return;
					}
					if (st.closed || sessionClosed || streams.get(streamId) !== st) return;
					st.touch();
					st.drained += 1;
					// Wisp v1 CONTINUE resets the client's credit counter to the
					// advertised value (non-additive). Advertising exactly the
					// drained frame count (>= CONTINUE_THRESHOLD) preserves
					// credits + queued + inFlight + drained === INITIAL_BUFFER_SIZE
					// so a compliant 16 KiB client with delayed CONTINUE + in-flight
					// frames can always spend its full advertised window.
					if (st.drained >= CONTINUE_THRESHOLD) {
						const grant = st.drained;
						st.drained = 0;
						st.credits += grant;
						safeSend(continuePacket(streamId, grant));
					}
				}
			} finally {
				st.draining = false;
			}
		};

		const handleFrameBytes = (bytes: Uint8Array) => {
			if (sessionClosed || bytes.byteLength < 5) return;
			if (bytes.byteLength > MAX_FRAME_BYTES) {
				abortSession(1009, "frame too large");
				return;
			}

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
				const host = new TextDecoder().decode(payload.subarray(3)).toLowerCase();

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

					const active: ActiveStream = {
						writer,
						touch: () => {},
						close: closeSocket,
						credits: INITIAL_BUFFER_SIZE,
						drained: 0,
						writeQueue: [],
						writeHead: 0,
						queuedBytes: 0,
						draining: false,
						closed: false,
					};

					active.touch = () => {
						if (active.closed || sessionClosed || streams.get(streamId) !== active) return;
						if (idleTimer !== undefined) clearTimeout(idleTimer);
						idleTimer = setTimeout(() => {
							terminateStream(streamId, active, CLOSE_TIMEOUT);
						}, STREAM_IDLE_TIMEOUT_MS);
					};

					streams.set(streamId, active);
					active.touch();

					void (async () => {
						const reader = sock.readable.getReader();
						try {
							for (;;) {
								const { value, done } = await reader.read();
								if (done || active.closed || sessionClosed || streams.get(streamId) !== active) break;
								if (value && value.byteLength > 0) {
									active.touch();
									if (!safeSend(packet(PACKET_DATA, streamId, value))) {
										break;
									}
								}
							}
						} catch {
							// ignore read errors
						} finally {
							terminateStream(streamId, active, CLOSE_VOLUNTARY);
						}
					})();
				} catch {
					safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_UNREACHABLE])));
				}
				return;
			}

			if (type === PACKET_DATA) {
				const st = streams.get(streamId);
				if (!st || st.closed) return;
				if (payload.byteLength > MAX_FRAME_PAYLOAD_BYTES) {
					terminateStream(streamId, st, CLOSE_INVALID);
					return;
				}
				if (
					st.credits <= 0 ||
					st.queuedBytes + payload.byteLength > MAX_STREAM_QUEUED_BYTES ||
					totalQueuedBytes + payload.byteLength > MAX_SESSION_QUEUED_BYTES
				) {
					terminateStream(streamId, st, CLOSE_BLOCKED);
					return;
				}
				st.credits -= 1;
				st.touch();
				st.writeQueue.push(payload);
				st.queuedBytes += payload.byteLength;
				totalQueuedBytes += payload.byteLength;
				if (!st.draining) {
					void drainStream(streamId, st);
				}
				return;
			}

			if (type === PACKET_CLOSE) {
				const st = streams.get(streamId);
				if (st) {
					terminateStream(streamId, st);
				}
			}
		};

		const drainIngress = async () => {
			drainingIngress = true;
			try {
				while (!sessionClosed && ingressHead < ingressQueue.length) {
					const item = ingressQueue[ingressHead];
					ingressQueue[ingressHead] = undefined as unknown as QueuedFrame;
					ingressHead += 1;
					if (ingressHead === ingressQueue.length) {
						ingressQueue.length = 0;
						ingressHead = 0;
					} else if (ingressHead >= 32 && ingressHead * 2 >= ingressQueue.length) {
						ingressQueue.splice(0, ingressHead);
						ingressHead = 0;
					}
					ingressBytes = Math.max(0, ingressBytes - item.size);
					const bytes = await toBytes(item.data);
					if (bytes && !sessionClosed) {
						handleFrameBytes(bytes);
					}
				}
			} catch {
				// ignore malformed frame conversion errors
			} finally {
				drainingIngress = false;
			}
		};

		server.addEventListener("message", (ev: MessageEvent) => {
			if (sessionClosed) return;
			const size = rawFrameByteLength(ev.data);
			if (size < 0) return;
			if (size > MAX_FRAME_BYTES) {
				abortSession(1009, "frame too large");
				return;
			}
			if (!drainingIngress && ingressHead === ingressQueue.length) {
				const direct = syncBytes(ev.data);
				if (direct) {
					handleFrameBytes(direct);
					return;
				}
			}
			const pendingFrames = ingressQueue.length - ingressHead;
			if (pendingFrames >= MAX_INGRESS_FRAMES || ingressBytes + size > MAX_INGRESS_BYTES) {
				abortSession(1008, "ingress queue overflow");
				return;
			}
			ingressQueue.push({ data: ev.data, size });
			ingressBytes += size;
			if (!drainingIngress) {
				void drainIngress();
			}
		});

		server.addEventListener("close", closeAll);
		server.addEventListener("error", closeAll);

		return new Response(null, { status: 101, webSocket: client });
	},
} satisfies ExportedHandler;
