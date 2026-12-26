const DNS_HOSTNAME_RE =
	/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$/;

export function isAllowed(host: string, port: number): boolean {
	if (port !== 443) return false;
	if (typeof host !== "string") return false;
	if (!host || host.length > 253 || !DNS_HOSTNAME_RE.test(host)) return false;
	// The Store bag serves the sign-in setup certificate outside *.apple.com.
	// Wisp cannot filter HTTPS paths, so allow only that exact CDN host.
	return (
		(host.length > ".apple.com".length && host.endsWith(".apple.com")) ||
		host === "s.mzstatic.com" ||
		host === "amp.shazam.com"
	);
}
