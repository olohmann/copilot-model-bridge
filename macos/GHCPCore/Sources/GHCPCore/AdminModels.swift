import Foundation

// Mirrors of the server's admin API JSON (internal/admin, internal/observe,
// internal/copilot). Records carry metadata only — never prompts or responses.

public struct TokenUsage: Codable, Sendable, Equatable {
    public var inputTokens: Int64 = 0
    public var outputTokens: Int64 = 0
    public var cacheReadTokens: Int64 = 0
    public var cacheWriteTokens: Int64 = 0
    public var reasoningTokens: Int64 = 0
    public var cost: Double = 0

    public init() {}
    public var totalTokens: Int64 { inputTokens + outputTokens }
}

public enum Outcome: String, Codable, Sendable, CaseIterable {
    case inFlight = "in_flight"
    case success
    case toolCalls = "tool_calls"
    case error
    case timeout
    case cancelled

    public var isFailure: Bool { self == .error || self == .timeout }
}

public struct RequestRecord: Codable, Sendable, Identifiable, Equatable {
    public var id: String
    public var api: String
    public var endpoint: String
    public var client: String
    public var model: String?
    public var stream: Bool
    public var reasoningEffort: String?
    public var attachments: Int?
    public var toolResume: Bool?
    public var toolCalls: [String]?
    public var start: Date
    public var firstTokenMs: Int64?
    public var durationMs: Int64
    public var status: Int?
    public var outcome: String
    public var errorType: String?
    public var errorMessage: String?
    public var usage: TokenUsage?

    public var outcomeValue: Outcome { Outcome(rawValue: outcome) ?? .error }
    public var displayModel: String { model?.isEmpty == false ? model! : "—" }
    public var toolNames: [String] { toolCalls ?? [] }
}

public struct ActivityEvent: Codable, Sendable {
    public var type: String
    public var record: RequestRecord
}

public struct ModelStats: Codable, Sendable, Identifiable, Equatable {
    public var model: String
    public var requests: Int64
    public var errors: Int64
    public var toolCalls: Int64
    public var p50Ms: Int64
    public var p95Ms: Int64
    public var usage: TokenUsage
    public var lastUsed: Date
    public var id: String { model }
}

public struct ActivityStats: Codable, Sendable, Equatable {
    public var since: Date
    public var requests: Int64
    public var errors: Int64
    public var inFlight: Int
    public var droppedEvents: Int64
    public var usage: TokenUsage
    public var models: [ModelStats]
    public var clients: [String: Int64]
}

public struct QuotaBucket: Codable, Sendable, Equatable {
    public var entitlement: Int64
    public var used: Int64
    public var remainingPercentage: Double
    public var unlimited: Bool
    public var overage: Double?
    public var resetDate: Date?
}

public struct CopilotHealth: Codable, Sendable, Equatable {
    public var checkedAt: Date?
    public var cliVersion: String?
    public var protocolVersion: Int?
    public var authenticated: Bool
    public var login: String?
    public var authType: String?
    public var host: String?
    public var authMessage: String?
    public var quota: [String: QuotaBucket]?
    public var modelCount: Int
    public var statusError: String?
    public var authError: String?
    public var quotaError: String?

    /// The quota bucket most relevant to chat usage, preferring premium interactions.
    public var primaryQuota: (name: String, bucket: QuotaBucket)? {
        guard let quota, !quota.isEmpty else { return nil }
        for key in ["premium_interactions", "chat"] {
            if let b = quota[key] { return (key, b) }
        }
        let key = quota.keys.sorted()[0]
        return (key, quota[key]!)
    }
}

public struct ServerStatus: Codable, Sendable, Equatable {
    public var version: String
    public var listenAddr: String
    public var pid: Int
    public var startedAt: Date
    public var uptimeSeconds: Int64
    public var parkedSessions: Int
    public var inFlight: Int
    public var health: CopilotHealth
}

struct RequestList: Codable, Sendable {
    var requests: [RequestRecord]
}

/// A model entry from the OpenAI-compatible GET /v1/models response.
public struct CatalogModel: Codable, Sendable, Equatable, Identifiable {
    public var id: String
    public var name: String?
    public var contextWindow: Int?
    public var supportsVision: Bool
    public var supportsReasoningEffort: Bool

    public init(id: String, name: String? = nil, contextWindow: Int? = nil, supportsVision: Bool = false, supportsReasoningEffort: Bool = false) {
        self.id = id
        self.name = name
        self.contextWindow = contextWindow
        self.supportsVision = supportsVision
        self.supportsReasoningEffort = supportsReasoningEffort
    }
}

struct ModelList: Codable, Sendable {
    var data: [CatalogModel]
}

public enum AdminJSON {
    /// Decoder for Go's snake_case JSON and RFC 3339 (nano) timestamps.
    public static func decoder() -> JSONDecoder {
        let d = JSONDecoder()
        d.keyDecodingStrategy = .convertFromSnakeCase
        d.dateDecodingStrategy = .custom { decoder in
            let c = try decoder.singleValueContainer()
            let s = try c.decode(String.self)
            if let date = parseRFC3339(s) { return date }
            throw DecodingError.dataCorruptedError(in: c, debugDescription: "invalid date \(s)")
        }
        return d
    }

    static func parseRFC3339(_ s: String) -> Date? {
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let d = fractional.date(from: s) { return d }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        if let d = plain.date(from: s) { return d }
        // Go emits up to nanosecond precision; trim to milliseconds and retry.
        if let dot = s.firstIndex(of: "."), let end = s[dot...].firstIndex(where: { $0 == "Z" || $0 == "+" || $0 == "-" }) {
            let frac = s[s.index(after: dot)..<end].prefix(3)
            return fractional.date(from: String(s[..<dot]) + "." + frac + String(s[end...]))
        }
        return nil
    }
}
