import Foundation

/// Points Claude Code at the bridge through `env` in ~/.claude/settings.json.
/// Only the two keys it owns are edited; the rest of the file, including its
/// formatting and key order, is left as it was.
public enum ClaudeCodeConfig {
    public static let baseURLKey = "ANTHROPIC_BASE_URL"
    public static let tokenKey = "ANTHROPIC_AUTH_TOKEN"
    /// Sent when the bridge has no API key: Claude Code needs some token to
    /// skip its own sign-in.
    public static let placeholderToken = "copilot-model-bridge"

    public static var defaultURL: URL {
        FileManager.default.homeDirectoryForCurrentUser.appending(path: ".claude/settings.json")
    }

    public struct Settings: Equatable, Sendable {
        public var port: Int
        public var apiKey: String?

        public init(port: Int, apiKey: String?) {
            self.port = port
            self.apiKey = apiKey
        }

        var baseURL: String { "http://127.0.0.1:\(port)" }
        var token: String { apiKey.flatMap { $0.isEmpty ? nil : $0 } ?? ClaudeCodeConfig.placeholderToken }
    }

    /// The file with `env` pointing at the bridge.
    public static func apply(_ s: Settings, to text: String) throws -> String {
        let values = [(baseURLKey, s.baseURL), (tokenKey, s.token)]
        if text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            let members = values.map { "    \(JSONText.quote($0.0)): \(JSONText.quote($0.1))" }.joined(separator: ",\n")
            return "{\n  \"env\": {\n\(members)\n  }\n}\n"
        }
        var doc = try JSONText(text)
        let root = try doc.rootObject()
        if let env = root.member("env") {
            guard doc.isObject(at: env.valueStart) else { throw RaycastConfig.ConfigError.unsupportedFormat("\"env\" is not an object") }
            for (key, value) in values {
                let object = try doc.object(at: doc.rootObject().member("env")!.valueStart)
                doc.set(key, to: JSONText.quote(value), in: object)
            }
        } else {
            let indent = doc.memberIndent(of: root)
            let inner = values.map { "\(indent)\(indent)\(JSONText.quote($0.0)): \(JSONText.quote($0.1))" }.joined(separator: ",\n")
            doc.set("env", to: "{\n\(inner)\n\(indent)}", in: root)
        }
        return doc.text
    }

    /// The file without the bridge's keys; `env` is dropped when nothing else
    /// is left in it.
    public static func remove(from text: String) throws -> String {
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return text }
        var doc = try JSONText(text)
        guard let env = try doc.rootObject().member("env"), doc.isObject(at: env.valueStart) else { return text }
        for key in [baseURLKey, tokenKey] {
            let object = try doc.object(at: doc.rootObject().member("env")!.valueStart)
            doc.remove(key, from: object)
        }
        if try doc.object(at: doc.rootObject().member("env")!.valueStart).members.isEmpty {
            doc.remove("env", from: try doc.rootObject())
        }
        return doc.text
    }

    /// Whether the file's base URL points at a bridge on this Mac.
    public static func isPresent(in text: String) -> Bool {
        env(in: text)[baseURLKey]?.hasPrefix("http://127.0.0.1:") == true
    }

    public static func isUpToDate(_ s: Settings, in text: String) -> Bool {
        let env = env(in: text)
        return env[baseURLKey] == s.baseURL && env[tokenKey] == s.token
    }

    static func env(in text: String) -> [String: String] {
        guard let data = text.data(using: .utf8),
              let root = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let env = root["env"] as? [String: Any] else { return [:] }
        return env.compactMapValues { $0 as? String }
    }
}

/// Gives Codex a `copilot` profile for the bridge: the profile file
/// ~/.codex/copilot.config.toml, which Codex layers over config.toml when run
/// with `--profile copilot`. The app owns that file; config.toml is never
/// touched.
public enum CodexConfig {
    public static let providerID = "copilot-model-bridge"
    public static let profile = "copilot"
    static let marker = "# Copilot Model Bridge profile for Codex: codex --profile copilot"

    public static var defaultURL: URL {
        FileManager.default.homeDirectoryForCurrentUser.appending(path: ".codex/\(profile).config.toml")
    }

    public struct Settings: Equatable, Sendable {
        public var port: Int
        public var apiKey: String?
        public var model: String

        public init(port: Int, apiKey: String?, model: String) {
            self.port = port
            self.apiKey = apiKey
            self.model = model
        }
    }

    public static func profileText(_ s: Settings) -> String {
        var lines = [
            marker,
            "# Written by the Copilot Model Bridge app, which replaces this file when settings change.",
            "model_provider = \"\(providerID)\"",
            "model = \(quote(s.model))",
            "",
            "[model_providers.\(providerID)]",
            "name = \"Copilot Model Bridge\"",
            "base_url = \(quote("http://127.0.0.1:\(s.port)/v1"))",
            "wire_api = \"responses\"",
        ]
        if let key = s.apiKey, !key.isEmpty {
            lines.append("http_headers = { Authorization = \(quote("Bearer \(key)")) }")
        }
        return lines.joined(separator: "\n") + "\n"
    }

    /// The profile file for `s`. A profile of the same name that the app did
    /// not write is left alone.
    public static func apply(_ s: Settings, to text: String) throws -> String {
        guard text.isEmpty || isPresent(in: text) else {
            throw RaycastConfig.ConfigError.unsupportedFormat("~/.codex/\(profile).config.toml exists and was not written by Copilot Model Bridge")
        }
        return profileText(s)
    }

    /// Whether the profile file is the app's.
    public static func isPresent(in text: String) -> Bool { text.hasPrefix(marker) }

    public static func isUpToDate(_ s: Settings, in text: String) -> Bool { text == profileText(s) }

    /// The model the profile uses when the user picked none: a Codex model
    /// if Copilot offers one, else the newest GPT model with the Responses API.
    public static func preferredModel(from models: [CopilotModel]) -> String? {
        let candidates = models.filter { $0.isAvailable && $0.endpoints.contains("/responses") }.map(\.id)
        return candidates.filter { $0.contains("codex") }.max(by: versionLess)
            ?? candidates.filter { $0.hasPrefix("gpt-") }.max(by: versionLess)
            ?? candidates.sorted().first
    }

    private static func versionLess(_ a: String, _ b: String) -> Bool {
        a.compare(b, options: .numeric) == .orderedAscending
    }

    static func quote(_ s: String) -> String {
        "\"" + s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"") + "\""
    }
}

/// A JSON document edited in place: members are replaced, inserted and
/// removed by their text spans, so everything else keeps its formatting.
struct JSONText {
    private(set) var text: String

    struct Member {
        var key: String
        var keyStart: Int
        var valueStart: Int
        var valueEnd: Int
    }

    struct Object {
        var open: Int
        var close: Int
        var members: [Member]

        func member(_ key: String) -> Member? { members.first { $0.key == key } }
    }

    init(_ text: String) throws {
        guard let data = text.data(using: .utf8), (try? JSONSerialization.jsonObject(with: data)) is [String: Any] else {
            throw RaycastConfig.ConfigError.unsupportedFormat("the file is not a JSON object")
        }
        self.text = text
    }

    private var bytes: [UInt8] { Array(text.utf8) }

    func rootObject() throws -> Object {
        let b = bytes
        return try object(at: skipSpace(b, 0))
    }

    func isObject(at i: Int) -> Bool {
        let b = bytes
        return i < b.count && b[i] == UInt8(ascii: "{")
    }

    func object(at start: Int) throws -> Object {
        let b = bytes
        guard start < b.count, b[start] == UInt8(ascii: "{") else { throw RaycastConfig.ConfigError.unsupportedFormat("expected a JSON object") }
        var members: [Member] = []
        var i = skipSpace(b, start + 1)
        if i < b.count, b[i] == UInt8(ascii: "}") { return Object(open: start, close: i, members: []) }
        while i < b.count {
            let keyStart = i
            let keyEnd = try skipString(b, i)
            let key = (try? JSONDecoder().decode(String.self, from: Data(b[keyStart..<keyEnd]))) ?? ""
            i = skipSpace(b, keyEnd)
            guard i < b.count, b[i] == UInt8(ascii: ":") else { break }
            let valueStart = skipSpace(b, i + 1)
            let valueEnd = try skipValue(b, valueStart)
            members.append(Member(key: key, keyStart: keyStart, valueStart: valueStart, valueEnd: valueEnd))
            i = skipSpace(b, valueEnd)
            if i < b.count, b[i] == UInt8(ascii: ",") { i = skipSpace(b, i + 1); continue }
            if i < b.count, b[i] == UInt8(ascii: "}") { return Object(open: start, close: i, members: members) }
            break
        }
        throw RaycastConfig.ConfigError.unsupportedFormat("malformed JSON object")
    }

    /// The indentation of the object's members, guessed from the first one,
    /// else two spaces deeper than the line that opens the object.
    func memberIndent(of object: Object) -> String {
        guard let first = object.members.first else { return lineIndent(at: object.open) + "  " }
        let indent = lineIndent(at: first.keyStart)
        return indent.isEmpty ? "  " : indent
    }

    /// The leading whitespace of the line containing byte i.
    func lineIndent(at i: Int) -> String {
        let b = bytes
        var start = i
        while start > 0, b[start - 1] != 0x0A { start -= 1 }
        var end = start
        while end < i, b[end] == 0x20 || b[end] == 0x09 { end += 1 }
        return String(decoding: b[start..<end], as: UTF8.self)
    }

    mutating func set(_ key: String, to value: String, in object: Object) {
        if let m = object.member(key) {
            replace(m.valueStart..<m.valueEnd, with: value)
            return
        }
        let indent = memberIndent(of: object)
        let entry = "\(JSONText.quote(key)): \(value)"
        if let last = object.members.last {
            replace(last.valueEnd..<last.valueEnd, with: ",\n\(indent)\(entry)")
        } else {
            replace(object.open + 1..<object.close, with: "\n\(indent)\(entry)\n\(lineIndent(at: object.open))")
        }
    }

    mutating func remove(_ key: String, from object: Object) {
        guard let index = object.members.firstIndex(where: { $0.key == key }) else { return }
        let m = object.members[index]
        if index > 0 {
            replace(object.members[index - 1].valueEnd..<m.valueEnd, with: "")
        } else if object.members.count > 1 {
            replace(m.keyStart..<object.members[1].keyStart, with: "")
        } else {
            replace(object.open + 1..<object.close, with: "")
        }
    }

    private mutating func replace(_ range: Range<Int>, with s: String) {
        var b = bytes
        b.replaceSubrange(range, with: Array(s.utf8))
        text = String(decoding: b, as: UTF8.self)
    }

    static func quote(_ s: String) -> String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = .withoutEscapingSlashes
        return String(decoding: (try? encoder.encode(s)) ?? Data("\"\"".utf8), as: UTF8.self)
    }

    private func skipSpace(_ b: [UInt8], _ from: Int) -> Int {
        var i = from
        while i < b.count, [0x20, 0x09, 0x0A, 0x0D].contains(b[i]) { i += 1 }
        return i
    }

    private func skipString(_ b: [UInt8], _ from: Int) throws -> Int {
        guard from < b.count, b[from] == UInt8(ascii: "\"") else { throw RaycastConfig.ConfigError.unsupportedFormat("expected a string") }
        var i = from + 1
        while i < b.count {
            switch b[i] {
            case UInt8(ascii: "\\"): i += 2
            case UInt8(ascii: "\""): return i + 1
            default: i += 1
            }
        }
        throw RaycastConfig.ConfigError.unsupportedFormat("unterminated string")
    }

    private func skipValue(_ b: [UInt8], _ from: Int) throws -> Int {
        guard from < b.count else { throw RaycastConfig.ConfigError.unsupportedFormat("missing value") }
        switch b[from] {
        case UInt8(ascii: "\""):
            return try skipString(b, from)
        case UInt8(ascii: "{"), UInt8(ascii: "["):
            var depth = 0
            var i = from
            while i < b.count {
                switch b[i] {
                case UInt8(ascii: "\""): i = try skipString(b, i); continue
                case UInt8(ascii: "{"), UInt8(ascii: "["): depth += 1
                case UInt8(ascii: "}"), UInt8(ascii: "]"):
                    depth -= 1
                    if depth == 0 { return i + 1 }
                default: break
                }
                i += 1
            }
            throw RaycastConfig.ConfigError.unsupportedFormat("unterminated value")
        default:
            var i = from
            while i < b.count, ![UInt8(ascii: ","), UInt8(ascii: "}"), UInt8(ascii: "]"), 0x20, 0x09, 0x0A, 0x0D].contains(b[i]) { i += 1 }
            return i
        }
    }
}
