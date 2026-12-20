import Foundation

/// Incremental Server-Sent Events parser. Feed it lines (without the trailing
/// newline); it returns the event data when a blank line completes an event.
/// Comment lines (starting with ":") are ignored; multiple data lines are
/// joined with "\n" per the SSE specification.
public struct SSELineParser: Sendable {
    private var data: [String] = []

    public init() {}

    public mutating func feed(_ rawLine: String) -> String? {
        let line = rawLine.hasSuffix("\r") ? String(rawLine.dropLast()) : rawLine
        if line.isEmpty {
            guard !data.isEmpty else { return nil }
            defer { data.removeAll(keepingCapacity: true) }
            return data.joined(separator: "\n")
        }
        if line.hasPrefix(":") { return nil }
        let field: Substring
        var value: Substring
        if let colon = line.firstIndex(of: ":") {
            field = line[..<colon]
            value = line[line.index(after: colon)...]
            if value.hasPrefix(" ") { value = value.dropFirst() }
        } else {
            field = Substring(line)
            value = ""
        }
        if field == "data" { data.append(String(value)) }
        return nil
    }
}

/// Exponential restart backoff for a supervised process: 1s, 2s, 4s … capped,
/// reset once the process has stayed up for `stableAfter`.
public struct RestartBackoff: Sendable, Equatable {
    public let initial: TimeInterval
    public let maximum: TimeInterval
    public let stableAfter: TimeInterval
    public private(set) var attempts = 0

    public init(initial: TimeInterval = 1, maximum: TimeInterval = 60, stableAfter: TimeInterval = 60) {
        self.initial = initial
        self.maximum = maximum
        self.stableAfter = stableAfter
    }

    /// Returns the delay before the next restart after a process that ran for
    /// `uptime` seconds exited unexpectedly.
    public mutating func nextDelay(afterUptime uptime: TimeInterval) -> TimeInterval {
        if uptime >= stableAfter { attempts = 0 }
        let delay = min(maximum, initial * pow(2, Double(attempts)))
        attempts += 1
        return delay
    }

    public mutating func reset() { attempts = 0 }
}

/// The client-side activity list: upserts live events into a bounded,
/// newest-first list of records.
public struct ActivityLog: Sendable {
    public private(set) var records: [RequestRecord] = []
    public let capacity: Int

    public init(capacity: Int = 500) { self.capacity = capacity }

    public mutating func replace(with records: [RequestRecord]) {
        self.records = Array(records.sorted { $0.start > $1.start }.prefix(capacity))
    }

    public mutating func apply(_ event: ActivityEvent) {
        if let i = records.firstIndex(where: { $0.id == event.record.id }) {
            // Never let a late update reopen a finished record.
            if records[i].outcomeValue != .inFlight, event.type != "finished" { return }
            records[i] = event.record
        } else {
            let i = records.firstIndex(where: { $0.start < event.record.start }) ?? records.count
            records.insert(event.record, at: i)
            if records.count > capacity { records.removeLast(records.count - capacity) }
        }
    }

    public var inFlight: [RequestRecord] { records.filter { $0.outcomeValue == .inFlight } }
}

/// Builds the environment for the supervised server: a minimal allow-list of
/// inherited variables (never GitHub tokens, so the server uses the user's own
/// `gh` login, found at `ghPath`), loopback binding and the admin settings.
public enum ProxyEnvironment {
    static let inheritedKeys = ["HOME", "USER", "LOGNAME", "PATH", "TMPDIR", "LANG", "LC_ALL", "SHELL"]

    public static func build(inherited: [String: String], port: Int, logLevel: String,
                             defaultModel: String, apiKey: String, adminToken: String, ghPath: String?) -> [String: String] {
        var env: [String: String] = [:]
        for key in inheritedKeys { if let v = inherited[key] { env[key] = v } }
        env["PATH"] = env["PATH"] ?? "/usr/bin:/bin:/usr/sbin:/sbin"
        env["HOST"] = "127.0.0.1"
        env["PORT"] = String(port)
        env["LOG_LEVEL"] = logLevel
        env["ADMIN_ADDR"] = "127.0.0.1:0"
        env["ADMIN_TOKEN"] = adminToken
        if let ghPath { env["GH_PATH"] = ghPath }
        env["EXIT_WITH_PARENT"] = "true"
        if !defaultModel.isEmpty { env["DEFAULT_MODEL"] = defaultModel }
        if !apiKey.isEmpty { env["API_KEY"] = apiKey }
        return env
    }
}
