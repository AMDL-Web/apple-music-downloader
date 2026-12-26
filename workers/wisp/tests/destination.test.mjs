import assert from "node:assert/strict";
import test from "node:test";
import { isAllowed } from "../src/destination.ts";

test("Store sign-in, provisioning and account initialization use allowed HTTPS hosts", () => {
	for (const host of [
		"init.itunes.apple.com", "xp.apple.com", "s.mzstatic.com", "fpinit.itunes.apple.com",
		"auth.itunes.apple.com", "gsa.apple.com", "gsas.apple.com", "gsd.apple.com",
		"sf-api-token-service.itunes.apple.com", "play.itunes.apple.com",
		"buy.itunes.apple.com", "musicstatus.itunes.apple.com", "amp-api.music.apple.com",
		"amp.shazam.com",
	]) {
		assert.equal(isAllowed(host, 443), true, host);
	}
});

test("the certificate exception does not admit other CDN hosts or ports", () => {
	for (const host of [
		"mzstatic.com", "is1-ssl.mzstatic.com", "audio-ssl.itunes.mzstatic.com",
		"other.s.mzstatic.com", "s.mzstatic.com.example.org", "nots.mzstatic.com",
	]) {
		assert.equal(isAllowed(host, 443), false, host);
	}
	assert.equal(isAllowed("s.mzstatic.com", 80), false);
	assert.equal(isAllowed("s.mzstatic.com", 8443), false);
});

test("destination allowlist rejects leading-dot and non-DNS hostnames", () => {
	for (const host of [
		".apple.com",
		"..apple.com",
		"a..apple.com",
		"apple.com.",
		"127.0.0.1?.apple.com",
		"foo#bar.apple.com",
		"foo\\bar.apple.com",
		"foo\x00.apple.com",
		"-bad.apple.com",
		"bad-.apple.com",
		`${"a".repeat(64)}.apple.com`,
		"init.itunes.apple.com\n",
	]) {
		assert.equal(isAllowed(host, 443), false, JSON.stringify(host));
	}
});
