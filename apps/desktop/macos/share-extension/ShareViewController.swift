import AppKit
import Foundation
import UniformTypeIdentifiers
import os

private let shareLog = Logger(subsystem: "me.lyjw.amdl.share", category: "share")

private final class PayloadCollector: @unchecked Sendable {
    private let lock = NSLock()
    private var texts: [String] = []

    func append(_ value: String) {
        let trimmed = value.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        lock.lock()
        texts.append(trimmed)
        lock.unlock()
    }

    func snapshot() -> [String] {
        lock.lock()
        defer { lock.unlock() }
        return texts
    }
}

@objc(ShareViewController)
final class ShareViewController: NSViewController {
    private var didStart = false
    private var didFinish = false

    override func loadView() {
        // Zero-chrome handoff: extract shared links and trigger AMDL in the
        // background without showing a compose sheet.
        self.view = NSView(frame: NSRect(x: 0, y: 0, width: 1, height: 1))
    }

    override func beginRequest(with context: NSExtensionContext) {
        super.beginRequest(with: context)
        processIfNeeded(context: context)
    }

    override func viewDidLoad() {
        super.viewDidLoad()
        if let context = self.extensionContext {
            processIfNeeded(context: context)
        }
    }

    private func processIfNeeded(context: NSExtensionContext) {
        guard !didStart else { return }
        didStart = true

        // Safety net so the host app never waits indefinitely on an unresponsive
        // item provider or LaunchServices handoff.
        DispatchQueue.main.asyncAfter(deadline: .now() + 5.0) { [weak self] in
            self?.finish(context: context)
        }

        let inputItems = (context.inputItems as? [NSExtensionItem]) ?? []
        let collector = PayloadCollector()
        let group = DispatchGroup()

        let urlType = UTType.url.identifier
        let textType = UTType.plainText.identifier

        for item in inputItems {
            if let content = item.attributedContentText?.string, !content.isEmpty {
                collector.append(content)
            }
            for provider in item.attachments ?? [] {
                if provider.hasItemConformingToTypeIdentifier(urlType) {
                    group.enter()
                    provider.loadItem(forTypeIdentifier: urlType, options: nil) { raw, _ in
                        if let text = Self.extractText(from: raw) {
                            collector.append(text)
                        }
                        group.leave()
                    }
                } else if provider.hasItemConformingToTypeIdentifier(textType) {
                    group.enter()
                    provider.loadItem(forTypeIdentifier: textType, options: nil) { raw, _ in
                        if let text = Self.extractText(from: raw) {
                            collector.append(text)
                        }
                        group.leave()
                    }
                }
            }
        }

        group.notify(queue: .main) { [weak self] in
            guard let self else { return }
            let links = Self.extractAppleMusicLinks(from: collector.snapshot())
            self.openAMDL(links: links, context: context)
        }
    }

    private func openAMDL(links: [String], context: NSExtensionContext) {
        var components = URLComponents()
        components.scheme = "amdl"
        components.host = "download"
        if !links.isEmpty {
            components.queryItems = links.map { URLQueryItem(name: "url", value: $0) }
        }
        guard let targetURL = components.url else {
            finish(context: context)
            return
        }

        let config = NSWorkspace.OpenConfiguration()
        config.activates = false
        NSWorkspace.shared.open(targetURL, configuration: config) { [weak self] _, error in
            if let error {
                shareLog.error("Failed to open amdl://download: \(error.localizedDescription, privacy: .public)")
            }
            DispatchQueue.main.async {
                self?.finish(context: context)
            }
        }
    }

    private func finish(context: NSExtensionContext) {
        guard !didFinish else { return }
        didFinish = true
        context.completeRequest(returningItems: nil, completionHandler: nil)
    }

    private nonisolated static func extractText(from raw: NSSecureCoding?) -> String? {
        if let url = raw as? URL {
            return url.absoluteString
        }
        if let nsurl = raw as? NSURL {
            return nsurl.absoluteString
        }
        if let str = raw as? String {
            return str
        }
        if let nsstr = raw as? NSString {
            return nsstr as String
        }
        if let data = raw as? Data {
            if let url = URL(dataRepresentation: data, relativeTo: nil) {
                return url.absoluteString
            }
            return String(data: data, encoding: .utf8)
        }
        return nil
    }

    private nonisolated static let linkRegex: NSRegularExpression? = {
        let pattern = #"https?://(?:[a-z0-9-]+\.)*music\.apple\.com/[^\s"'<>]+|\bisrc:(?:[a-z]{2}:)?[a-z]{2}-?[a-z0-9]{3}-?\d{2}-?\d{5}\b"#
        return try? NSRegularExpression(pattern: pattern, options: [.caseInsensitive])
    }()

    private nonisolated static func extractAppleMusicLinks(from texts: [String]) -> [String] {
        guard let regex = linkRegex else { return [] }
        var seen = Set<String>()
        var out: [String] = []
        let trimChars = CharacterSet(charactersIn: ".,;)")
        for text in texts {
            let ns = text as NSString
            let range = NSRange(location: 0, length: ns.length)
            for match in regex.matches(in: text, options: [], range: range) {
                let raw = ns.substring(with: match.range)
                let cleaned = raw.trimmingCharacters(in: trimChars)
                if !cleaned.isEmpty && seen.insert(cleaned).inserted {
                    out.append(cleaned)
                    if out.count >= 50 {
                        return out
                    }
                }
            }
        }
        return out
    }
}
