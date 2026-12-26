import Foundation

/// Generates and maintains Copilot Model Bridge's own provider entry (`id: ghcp-local`) in
/// Raycast's `providers.yaml`, without touching any other content. The
/// entry is wrapped in marker comments; everything outside the markers is
/// preserved byte for byte.
public enum RaycastConfig {
    public static let providerID = "ghcp-local"
    public static let providerName = "GitHub Copilot (local)"
    static let beginMarkerPrefix = "# >>> ghcp-local"
    static let beginMarker = "# >>> ghcp-local (managed by Copilot Model Bridge; edits inside this block are replaced on sync)"
    static let endMarker = "# <<< ghcp-local"

    public enum ConfigError: Error, LocalizedError, Equatable {
        case unsupportedFormat(String)

        public var errorDescription: String? {
            switch self {
            case let .unsupportedFormat(why):
                "providers.yaml uses a layout GHCP can't edit safely (\(why)). Use “Copy Raycast snippet” instead."
            }
        }
    }

    /// The desired provider configuration.
    public struct Provider: Sendable, Equatable {
        public var port: Int
        public var apiKey: String?
        public var models: [CatalogModel]

        public init(port: Int, apiKey: String? = nil, models: [CatalogModel]) {
            self.port = port
            self.apiKey = apiKey
            self.models = models
        }

        public var baseURL: String { "http://127.0.0.1:\(port)/v1" }
    }

    // MARK: Generation

    /// The managed block (including marker comments) for a list item indent.
    public static func block(for provider: Provider, indent: String = "  ") -> [String] {
        var l: [String] = [indent + beginMarker]
        let i = indent + "  "
        l.append(indent + "- id: \(providerID)")
        l.append(i + "name: \(quote(providerName))")
        l.append(i + "base_url: \(provider.baseURL)")
        if let key = provider.apiKey, !key.isEmpty {
            l.append(i + "api_keys:")
            l.append(i + "  \(providerID): \(quote(key))")
        }
        l.append(i + "models:")
        for m in provider.models {
            let mi = i + "    "
            l.append(i + "  - id: \(scalar(m.id))")
            l.append(mi + "name: \(quote(displayName(for: m)))")
            if let ctx = m.contextWindow, ctx > 0 { l.append(mi + "context: \(ctx)") }
            l.append(mi + "abilities:")
            for (ability, supported) in [
                ("temperature", false),
                ("vision", m.supportsVision),
                ("system_message", true),
                ("tools", true),
                ("reasoning_effort", m.supportsReasoningEffort),
            ] {
                l.append(mi + "  \(ability):")
                l.append(mi + "    supported: \(supported)")
            }
        }
        l.append(indent + endMarker)
        return l
    }

    /// A standalone providers.yaml snippet for manual use.
    public static func snippet(for provider: Provider) -> String {
        (["providers:"] + block(for: provider)).joined(separator: "\n") + "\n"
    }

    public static func displayName(for model: CatalogModel) -> String {
        // Never "Auto": that would be confused with Raycast's own Auto model.
        if model.id == "auto" { return "Copilot Auto" }
        if let name = model.name?.trimmingCharacters(in: .whitespaces), !name.isEmpty { return name }
        return model.id.split(separator: "-").map { part in
            let p = String(part)
            if ["gpt", "mai"].contains(p.lowercased()) { return p.uppercased() }
            return p.prefix(1).uppercased() + p.dropFirst()
        }.joined(separator: " ")
    }

    // MARK: Editing

    /// Returns `text` with the managed provider inserted or replaced.
    public static func apply(_ provider: Provider, to text: String) throws -> String {
        var doc = Document(text)
        let indent = try doc.itemIndent()
        let newBlock = block(for: provider, indent: indent)
        if let range = try doc.managedRange() {
            doc.lines.replaceSubrange(range, with: newBlock)
        } else {
            try doc.insertIntoProviders(newBlock)
        }
        return doc.text
    }

    /// Returns `text` without the managed provider (unchanged if absent).
    public static func remove(from text: String) throws -> String {
        var doc = Document(text)
        guard let range = try doc.managedRange() else { return text }
        doc.lines.removeSubrange(range)
        return doc.text
    }

    /// Model IDs in the managed provider, or nil when it is absent.
    public static func managedModelIDs(in text: String) throws -> [String]? {
        let doc = Document(text)
        guard let range = try doc.managedRange() else { return nil }
        return modelEntries(Array(doc.lines[range])).map(\.id)
    }

    /// Values of every `api_keys` entry in `text` (any provider).
    public static func apiKeyValues(in text: String) -> Set<String> {
        var values = Set<String>()
        var keysIndent: Int?
        for line in Document(text).lines {
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            let indent = Document.indentOf(line)
            if let ki = keysIndent {
                if Document.isBlank(line) || trimmed.hasPrefix("#") { continue }
                if indent > ki, let colon = trimmed.firstIndex(of: ":") {
                    var v = trimmed[trimmed.index(after: colon)...].trimmingCharacters(in: .whitespaces)
                    if let hash = v.range(of: " #") { v = String(v[..<hash.lowerBound]) }
                    v = v.trimmingCharacters(in: CharacterSet(charactersIn: "\"'"))
                    if !v.isEmpty { values.insert(v) }
                    continue
                }
                keysIndent = nil
            }
            if trimmed == "api_keys:" || trimmed.hasPrefix("api_keys: #") { keysIndent = indent }
        }
        return values
    }

    /// Replaces every API key value found in `texts` with bullets.
    public static func maskSecrets(_ lines: [LineDiff.Line], from texts: [String]) -> [LineDiff.Line] {
        let secrets = texts.reduce(into: Set<String>()) { $0.formUnion(apiKeyValues(in: $1)) }
            .filter { $0.count >= 4 }
            .sorted { $0.count > $1.count }
        guard !secrets.isEmpty else { return lines }
        return lines.map { line in
            var l = line
            for secret in secrets { l.text = l.text.replacingOccurrences(of: secret, with: "••••••") }
            return l
        }
    }

    public static func isUpToDate(_ provider: Provider, in text: String) -> Bool {
        (try? apply(provider, to: text)) == text
    }

    /// Model-level changes between the current file and the desired provider.
    public static func changes(from text: String, to provider: Provider) throws -> ModelChanges {
        let doc = Document(text)
        let range = try doc.managedRange()
        let old = range.map { modelEntries(Array(doc.lines[$0])) } ?? []
        let new = modelEntries(block(for: provider, indent: try doc.itemIndent()))
        let oldMap = Dictionary(old.map { ($0.id, $0.lines) }, uniquingKeysWith: { a, _ in a })
        let newMap = Dictionary(new.map { ($0.id, $0.lines) }, uniquingKeysWith: { a, _ in a })
        return ModelChanges(
            added: new.map(\.id).filter { oldMap[$0] == nil },
            removed: old.map(\.id).filter { newMap[$0] == nil },
            changed: new.map(\.id).filter { id in oldMap[id].map { $0 != newMap[id] } ?? false },
            providerPresent: range != nil
        )
    }

    static func modelEntries(_ blockLines: [String]) -> [(id: String, lines: [String])] {
        var entries: [(id: String, lines: [String])] = []
        var modelIndent: Int?
        for line in blockLines {
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            let indent = line.prefix { $0 == " " }.count
            if trimmed.hasPrefix("- id:"), trimmed != "- id: \(providerID)",
               modelIndent == nil || indent == modelIndent {
                modelIndent = indent
                let id = trimmed.dropFirst("- id:".count).trimmingCharacters(in: .whitespaces)
                    .trimmingCharacters(in: CharacterSet(charactersIn: "\"'"))
                entries.append((id, [trimmed]))
            } else if let mi = modelIndent, indent > mi, !entries.isEmpty {
                entries[entries.count - 1].lines.append(trimmed)
            } else if let mi = modelIndent, indent <= mi, !trimmed.isEmpty {
                modelIndent = trimmed.hasPrefix("- id:") ? modelIndent : nil
            }
        }
        return entries
    }

    // MARK: YAML scalars

    static func quote(_ s: String) -> String {
        "\"" + s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"") + "\""
    }

    static func scalar(_ s: String) -> String {
        let safe = !s.isEmpty && s.unicodeScalars.allSatisfy {
            CharacterSet.alphanumerics.contains($0) || "._/-".unicodeScalars.contains($0)
        } && !["true", "false", "null", "yes", "no", "on", "off"].contains(s.lowercased())
            && Double(s) == nil
        return safe ? s : quote(s)
    }

    // MARK: Document

    struct Document {
        var lines: [String]
        let trailingNewline: Bool

        init(_ text: String) {
            trailingNewline = text.isEmpty || text.hasSuffix("\n")
            var parts = text.components(separatedBy: "\n")
            if trailingNewline, parts.last == "" { parts.removeLast() }
            lines = parts
        }

        var text: String {
            lines.joined(separator: "\n") + (trailingNewline && !lines.isEmpty ? "\n" : "")
        }

        static func indentOf(_ line: String) -> Int { line.prefix { $0 == " " }.count }
        static func isBlank(_ line: String) -> Bool { line.trimmingCharacters(in: .whitespaces).isEmpty }

        func providersIndex() throws -> Int? {
            for (i, line) in lines.enumerated() where line.hasPrefix("providers:") {
                let rest = line.dropFirst("providers:".count).trimmingCharacters(in: .whitespaces)
                if rest.isEmpty || rest.hasPrefix("#") { return i }
                throw ConfigError.unsupportedFormat("inline providers list")
            }
            return nil
        }

        func itemIndent() throws -> String {
            if lines.contains(where: { $0.contains("\t") }) {
                throw ConfigError.unsupportedFormat("tab indentation")
            }
            guard let p = try providersIndex() else { return "  " }
            for line in lines[(p + 1)...] where !Document.isBlank(line) && !line.trimmingCharacters(in: .whitespaces).hasPrefix("#") {
                if line.trimmingCharacters(in: .whitespaces).hasPrefix("- ") {
                    return String(repeating: " ", count: Document.indentOf(line))
                }
                break
            }
            return "  "
        }

        /// The managed lines: marker-delimited, or an unmarked `- id: ghcp-local` item.
        func managedRange() throws -> Range<Int>? {
            if let b = lines.firstIndex(where: { $0.trimmingCharacters(in: .whitespaces).hasPrefix(RaycastConfig.beginMarkerPrefix) }) {
                guard let e = lines[(b + 1)...].firstIndex(where: { $0.trimmingCharacters(in: .whitespaces).hasPrefix(RaycastConfig.endMarker) }) else {
                    throw ConfigError.unsupportedFormat("unterminated GHCP block")
                }
                return b..<(e + 1)
            }
            let item = "- id: \(RaycastConfig.providerID)"
            guard let s = lines.firstIndex(where: {
                let t = $0.trimmingCharacters(in: .whitespaces)
                return t == item || t == "- id: \"\(RaycastConfig.providerID)\"" || t == "- id: '\(RaycastConfig.providerID)'"
            }) else { return nil }
            let indent = Document.indentOf(lines[s])
            var e = s + 1
            while e < lines.count {
                let line = lines[e]
                if !Document.isBlank(line), Document.indentOf(line) <= indent { break }
                e += 1
            }
            while e > s + 1, Document.isBlank(lines[e - 1]) { e -= 1 }
            return s..<e
        }

        mutating func insertIntoProviders(_ block: [String]) throws {
            guard let p = try providersIndex() else {
                while let last = lines.last, Document.isBlank(last) { lines.removeLast() }
                if !lines.isEmpty { lines.append("") }
                lines.append("providers:")
                lines.append(contentsOf: block)
                return
            }
            var end = p + 1
            while end < lines.count {
                let line = lines[end]
                if !Document.isBlank(line), Document.indentOf(line) == 0, !line.hasPrefix("#"), !line.hasPrefix("- ") { break }
                end += 1
            }
            var at = end
            while at > p + 1, Document.isBlank(lines[at - 1]) || (Document.indentOf(lines[at - 1]) == 0 && lines[at - 1].hasPrefix("#")) {
                at -= 1
            }
            lines.insert(contentsOf: block, at: at)
        }
    }
}

public struct ModelChanges: Sendable, Equatable {
    public var added: [String]
    public var removed: [String]
    public var changed: [String]
    public var providerPresent: Bool

    public var isEmpty: Bool { added.isEmpty && removed.isEmpty && changed.isEmpty && providerPresent }
}

/// A minimal line diff for previewing configuration changes.
public enum LineDiff {
    public enum Kind: Sendable, Equatable { case context, added, removed, gap }

    public struct Line: Sendable, Equatable, Identifiable {
        public var id: Int
        public var kind: Kind
        public var text: String
    }

    public static func compute(old: String, new: String, context: Int = 3) -> [Line] {
        let a = RaycastConfig.Document(old).lines
        let b = RaycastConfig.Document(new).lines
        var ops: [(Kind, String)] = []
        let n = a.count, m = b.count
        if n * m > 4_000_000 {
            ops = a.map { (.removed, $0) } + b.map { (.added, $0) }
        } else {
            var lcs = [[Int32]](repeating: [Int32](repeating: 0, count: m + 1), count: n + 1)
            for i in stride(from: n - 1, through: 0, by: -1) {
                for j in stride(from: m - 1, through: 0, by: -1) {
                    lcs[i][j] = a[i] == b[j] ? lcs[i + 1][j + 1] + 1 : max(lcs[i + 1][j], lcs[i][j + 1])
                }
            }
            var i = 0, j = 0
            while i < n || j < m {
                if i < n, j < m, a[i] == b[j] { ops.append((.context, a[i])); i += 1; j += 1 }
                else if i < n, j == m || lcs[i + 1][j] >= lcs[i][j + 1] { ops.append((.removed, a[i])); i += 1 }
                else { ops.append((.added, b[j])); j += 1 }
            }
        }
        // Keep only `context` unchanged lines around changes.
        let changed = ops.indices.filter { ops[$0].0 != .context }
        var keep = Set<Int>()
        for c in changed { for k in max(0, c - context)...min(ops.count - 1, c + context) { keep.insert(k) } }
        var out: [Line] = []
        var last = -1
        for k in keep.sorted() {
            if last >= 0, k > last + 1 { out.append(Line(id: out.count, kind: .gap, text: "…")) }
            out.append(Line(id: out.count, kind: ops[k].0, text: ops[k].1))
            last = k
        }
        return out
    }
}

/// Reads and atomically writes Raycast's providers.yaml with backups and
/// optimistic concurrency.
public struct RaycastConfigFile: Sendable {
    public let url: URL

    public enum WriteError: Error, LocalizedError, Equatable {
        case changedOnDisk
        case verificationFailed

        public var errorDescription: String? {
            switch self {
            case .changedOnDisk: "The file changed since the preview was shown. Review the changes again."
            case .verificationFailed: "The written file did not match the expected content."
            }
        }
    }

    public init(url: URL = FileManager.default.homeDirectoryForCurrentUser
        .appending(path: ".config/raycast/ai/providers.yaml")) {
        self.url = url
    }

    /// The current file content ("" when the file does not exist).
    public func read() throws -> String {
        guard FileManager.default.fileExists(atPath: url.path) else { return "" }
        return try String(contentsOf: url, encoding: .utf8)
    }

    /// Writes `newText` if the file still contains `expected`. Returns the
    /// backup URL (nil when there was no prior file).
    @discardableResult
    public func write(_ newText: String, expecting expected: String, now: Date = Date()) throws -> URL? {
        let fm = FileManager.default
        guard try read() == expected else { throw WriteError.changedOnDisk }
        let dir = url.deletingLastPathComponent()
        try fm.createDirectory(at: dir, withIntermediateDirectories: true)

        var permissions: NSNumber = 0o600
        var backup: URL?
        if fm.fileExists(atPath: url.path) {
            if let p = try fm.attributesOfItem(atPath: url.path)[.posixPermissions] as? NSNumber { permissions = p }
            let stamp = ISO8601DateFormatter().string(from: now).replacingOccurrences(of: ":", with: "")
            let b = dir.appending(path: "\(url.lastPathComponent).backup.ghcp.\(stamp)")
            try? fm.removeItem(at: b)
            try fm.copyItem(at: url, to: b)
            backup = b
        }
        let tmp = dir.appending(path: ".\(url.lastPathComponent).ghcp-\(UUID().uuidString)")
        // The content may hold an API key, so the file is private from the start.
        let fd = open(tmp.path, O_WRONLY | O_CREAT | O_EXCL, 0o600)
        guard fd >= 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
        do {
            let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
            try handle.write(contentsOf: Data(newText.utf8))
            try handle.close()
            try fm.setAttributes([.posixPermissions: permissions], ofItemAtPath: tmp.path)
        } catch {
            try? fm.removeItem(at: tmp)
            throw error
        }
        guard rename(tmp.path, url.path) == 0 else {
            let err = POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO)
            try? fm.removeItem(at: tmp)
            throw err
        }
        guard try read() == newText else { throw WriteError.verificationFailed }
        pruneBackups()
        return backup
    }

    /// How many backups of the file are kept.
    static let maxBackups = 5

    /// Deletes all but the newest backups: old ones may hold old API keys.
    /// Only names this type writes are considered.
    private func pruneBackups() {
        let fm = FileManager.default
        let dir = url.deletingLastPathComponent()
        let prefix = "\(url.lastPathComponent).backup.ghcp."
        let backups = ((try? fm.contentsOfDirectory(atPath: dir.path)) ?? []).filter {
            $0.hasPrefix(prefix) && $0.dropFirst(prefix.count).wholeMatch(of: /\d{4}-\d{2}-\d{2}T\d{6}Z/) != nil
        }
        // The timestamps sort chronologically.
        for name in backups.sorted().dropLast(Self.maxBackups) {
            try? fm.removeItem(at: dir.appending(path: name))
        }
    }

    /// Deletes the file if it still contains `expected`, keeping a backup.
    /// Returns the backup URL (nil when there was no file).
    @discardableResult
    public func delete(expecting expected: String, now: Date = Date()) throws -> URL? {
        let fm = FileManager.default
        guard try read() == expected else { throw WriteError.changedOnDisk }
        guard fm.fileExists(atPath: url.path) else { return nil }
        let stamp = ISO8601DateFormatter().string(from: now).replacingOccurrences(of: ":", with: "")
        let backup = url.deletingLastPathComponent().appending(path: "\(url.lastPathComponent).backup.ghcp.\(stamp)")
        try? fm.removeItem(at: backup)
        try fm.moveItem(at: url, to: backup)
        pruneBackups()
        return backup
    }
}
