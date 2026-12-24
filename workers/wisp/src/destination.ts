export function isAllowed(host: string, port: number): boolean {
	if (port !== 443) return false;
	if (!host || host.length > 253 || /[\s/@:]/.test(host)) return false;
	// The Store bag serves the sign-in setup certificate outside *.apple.com.
	// Wisp cannot filter HTTPS paths, so allow only that exact CDN host.
	return host.endsWith(".apple.com") || host === "s.mzstatic.com" || host === "amp.shazam.com";
}
